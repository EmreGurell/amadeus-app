import { execFileSync, spawn } from 'node:child_process';
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { secretDirOf } from './secret-env';

// Real process: a small entry script that imports the same bootstrap module
// main.ts imports first. Fake secret values only.
const FAKE_GW = 'fake-gateway-token-77aa11';
const FAKE_GH = 'fake-github-secret-55bb22';

const darwin = process.platform === 'darwin';
const hasExecve =
  typeof (process as { execve?: unknown }).execve === 'function';
const maybe = darwin && hasExecve ? describe : describe.skip;

// kern.procargs2 of a pid, read the way any same-user process can.
const PROCARGS_PY = `
import ctypes, ctypes.util, sys
libc = ctypes.CDLL(ctypes.util.find_library('c'), use_errno=True)
pid = int(sys.argv[1])
mib = (ctypes.c_int * 3)(1, 49, pid)
size = ctypes.c_size_t(0)
if libc.sysctl(mib, 3, None, ctypes.byref(size), None, 0) != 0:
    sys.exit(2)
buf = ctypes.create_string_buffer(size.value)
if libc.sysctl(mib, 3, buf, ctypes.byref(size), None, 0) != 0:
    sys.exit(3)
sys.stdout.buffer.write(buf.raw[:size.value])
`;

maybe('secret-env in a real process (darwin)', () => {
  let work: string;
  let outDir: string;

  beforeAll(() => {
    work = mkdtempSync(join(tmpdir(), 'secret-env-proc-'));
    outDir = join(work, 'out');
    const tsc = resolve(__dirname, '../node_modules/.bin/tsc');
    execFileSync(
      tsc,
      [
        resolve(__dirname, 'secret-env-boot.ts'),
        '--outDir',
        outDir,
        '--module',
        'commonjs',
        '--target',
        'es2022',
        '--skipLibCheck',
        '--types',
        'node',
        '--typeRoots',
        resolve(__dirname, '../node_modules/@types'),
      ],
      { stdio: 'pipe' },
    );
  }, 60_000);

  it('keeps PID, hides the values from procargs2, deletes the file, restores process.env', async () => {
    const entry = join(work, 'entry.js');
    const bootPath = join(outDir, 'secret-env-boot.js');
    writeFileSync(
      entry,
      `require(${JSON.stringify(bootPath)});
const { readdirSync } = require('node:fs');
const dir = ${JSON.stringify(secretDirOf(work))};
// Report on stdout once asked, then wait to be inspected.
console.log(JSON.stringify({
  pid: process.pid,
  gw: process.env.AMADEUS_GATEWAY_TOKEN,
  gh: process.env.GITHUB_OAUTH_CLIENT_SECRET,
  marker: process.env.AMADEUS_SECRET_FILE ?? null,
  left: readdirSync(dir),
}));
setInterval(() => {}, 1000);
`,
    );
    const env = {
      PATH: process.env.PATH ?? '',
      HOME: work,
      AMADEUS_GATEWAY_TOKEN: FAKE_GW,
      GITHUB_OAUTH_CLIENT_SECRET: FAKE_GH,
    };
    const child = spawn(process.execPath, [entry], {
      env,
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    try {
      const startedPid = child.pid as number;
      let timer: NodeJS.Timeout | undefined;
      const line = await new Promise<string>((res, rej) => {
        let buf = '';
        child.stdout.on('data', (d: Buffer) => {
          buf += d.toString();
          if (buf.includes('\n')) res(buf);
        });
        child.on('error', rej);
        child.on('exit', (code) => rej(new Error(`exited ${code}`)));
        timer = setTimeout(() => rej(new Error('timeout')), 15_000);
      });
      clearTimeout(timer);
      const report = JSON.parse(line);
      expect(report.pid).toBe(startedPid);
      expect(report.gw).toBe(FAKE_GW);
      expect(report.gh).toBe(FAKE_GH);
      expect(report.marker).toBeNull();
      expect(report.left).toEqual([]);
      expect(readdirSync(secretDirOf(work))).toEqual([]);
      const args = execFileSync(
        'python3',
        ['-I', '-c', PROCARGS_PY, String(startedPid)],
        {
          maxBuffer: 1 << 20,
        },
      ).toString('latin1');
      expect(args).toContain('HOME=' + work);
      expect(args).not.toContain(FAKE_GW);
      expect(args).not.toContain(FAKE_GH);
    } finally {
      child.kill('SIGKILL');
    }
    expect(existsSync(secretDirOf(work))).toBe(true);
  }, 60_000);

  it('stops with a non-zero exit when the hand-over cannot be read, and re-execs past a planted marker', async () => {
    const entry = join(work, 'entry2.js');
    writeFileSync(
      entry,
      `require(${JSON.stringify(join(outDir, 'secret-env-boot.js'))});
console.log('started');
setTimeout(() => process.exit(0), 200);
`,
    );
    const run = (extra: Record<string, string>) =>
      new Promise<{ code: number | null; out: string; err: string }>((res) => {
        const child = spawn(process.execPath, [entry], {
          env: { PATH: process.env.PATH ?? '', HOME: work, ...extra },
          stdio: ['ignore', 'pipe', 'pipe'],
        });
        let out = '';
        let err = '';
        child.stdout.on('data', (d: Buffer) => (out += d.toString()));
        child.stderr.on('data', (d: Buffer) => (err += d.toString()));
        child.on('exit', (code) => res({ code, out, err }));
      });
    // A marker with no secret and nothing behind it: a failed transfer.
    const failed = await run({
      AMADEUS_SECRET_FILE: join(secretDirOf(work), 'missing.json'),
    });
    expect(failed.code).toBe(1);
    expect(failed.out).not.toContain('started');
    expect(failed.err).toContain('süreç durduruluyor');
    expect(failed.err).not.toContain(FAKE_GW);
    // A planted marker beside a secret: the secret still moves, the start succeeds.
    const planted = await run({
      AMADEUS_SECRET_FILE: '/tmp/planted.json',
      AMADEUS_GATEWAY_TOKEN: FAKE_GW,
    });
    expect(planted.code).toBe(0);
    expect(planted.out).toContain('started');
  }, 60_000);
});
