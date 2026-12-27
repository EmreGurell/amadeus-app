import * as childProcess from 'node:child_process';
import { EventEmitter } from 'node:events';
import { PassThrough, Readable } from 'node:stream';
import { mkdtemp, readFile, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { SkillImportService } from './skill-import.service';
import type { DrizzleDb } from '../db/client';

const oid = 'a'.repeat(40);
const treeEntry = (path: string, mode = '100644') => `${mode} blob ${oid}\t${path}\0`;

describe('SkillImportService bounded discovery (no git process)', () => {
  let service: SkillImportService;
  let dir: string;

  beforeEach(async () => {
    service = new SkillImportService({} as DrizzleDb);
    dir = await mkdtemp(join(tmpdir(), 'amadeus-discovery-'));
  });

  afterEach(async () => {
    jest.restoreAllMocks();
    await rm(dir, { recursive: true, force: true });
  });

  function mockTree(tree: string, content = '# real skill') {
    return jest.spyOn(service as any, 'discoveryGit').mockImplementation(async (...args: unknown[]) => {
      const [argv, , , , consume] = args as [string[], string, number, string, (stream: Readable) => Promise<void>];
      if (consume) {
        // Split inside records/UTF-8 to exercise the streaming decoder.
        const data = Buffer.from(argv[0] === 'ls-tree' ? tree : content);
        const chunks: Buffer[] = [];
        const size = data.length > 10_000 ? 16_384 : 1;
        for (let i = 0; i < data.length; i += size) chunks.push(data.subarray(i, i + size));
        await consume(Readable.from(chunks));
      }
      return '';
    });
  }

  it('requests a shallow blobless clone without checking out the repository', async () => {
    const run = jest.spyOn(service as any, 'discoveryGit').mockResolvedValue('');
    const deadline = Date.now() + 120_000;
    await service['clone']('https://github.com/example/skills', 'topic', dir, deadline);
    expect(run).toHaveBeenCalledWith(
      ['clone', '--depth', '1', '--filter=blob:none', '--no-checkout', '--quiet', '--branch', 'topic', '--', 'https://github.com/example/skills', dir],
      dir, deadline, 'Repo clone',
    );
  });

  it('skips symlink tree entries and ignored directories before downloading blobs', async () => {
    const run = mockTree([
      treeEntry('SKILL.md', '120000'),
      treeEntry('linked', '120000'),
      treeEntry('node_modules/pkg/SKILL.md'),
      treeEntry('skills/vendor/SKILL.md'),
      treeEntry('README.md'),
      treeEntry('skills/normal/SKILL.md'),
    ].join(''));
    await service['materializeDiscoveryFiles'](dir, Date.now() + 120_000);
    expect(run).toHaveBeenCalledTimes(2); // tree + the only regular marker
    const candidates = await service['walkCandidates'](dir);
    expect(candidates.map((file) => file.relPath)).toEqual(['skills/normal/SKILL.md']);
    expect(await readdir(dir)).toEqual(['skills']);
  });

  it('downloads root manifests and literal paths with whitespace/metacharacters', async () => {
    const path = 'skills/ö [x]*\tline\nbreak/SKILL.md';
    mockTree(treeEntry(path) + treeEntry('package.json') + treeEntry('pyproject.toml') + treeEntry('nested/package.json'));
    await service['materializeDiscoveryFiles'](dir, Date.now() + 120_000);
    expect(await readFile(join(dir, path), 'utf8')).toBe('# real skill');
    expect(await readFile(join(dir, 'package.json'), 'utf8')).toBe('# real skill');
    expect(await readFile(join(dir, 'pyproject.toml'), 'utf8')).toBe('# real skill');
    expect(await readdir(dir)).not.toContain('nested');
  });

  it('caps markers at 40 while still checking root MCP manifests', async () => {
    const run = mockTree(Array.from({ length: 45 }, (_, i) => treeEntry(`skills/${i}/SKILL.md`)).join('') + treeEntry('package.json'));
    await service['materializeDiscoveryFiles'](dir, Date.now() + 120_000);
    expect(run).toHaveBeenCalledTimes(42); // tree + 40 markers + manifest
    expect(await service['walkCandidates'](dir)).toHaveLength(40);
    expect(await readFile(join(dir, 'package.json'), 'utf8')).toBe('# real skill');
  });

  it('stops selecting markers after the directory-entry budget', async () => {
    const run = mockTree(Array.from({ length: 20_000 }, (_, i) => treeEntry(`files/${i}.txt`)).join('') + treeEntry('late/SKILL.md'));
    await service['materializeDiscoveryFiles'](dir, Date.now() + 120_000);
    expect(run).toHaveBeenCalledTimes(1);
  });

  it('rejects traversal and .git paths from a malformed tree', async () => {
    const run = mockTree(treeEntry('../SKILL.md') + treeEntry('.git/SKILL.md') + treeEntry('/SKILL.md'));
    await service['materializeDiscoveryFiles'](dir, Date.now() + 120_000);
    expect(run).toHaveBeenCalledTimes(1);
    expect(await readdir(dir)).toEqual([]);
  });

  function fakeGit(stderr: string, code: number | null, signal: string | null = null) {
    const child = Object.assign(new EventEmitter(), {
      stdin: new PassThrough(), stdout: new PassThrough(), stderr: new PassThrough(), kill: jest.fn(),
    });
    jest.spyOn(jest.requireActual<typeof childProcess>('node:child_process'), 'spawn').mockImplementation((() => {
      process.nextTick(() => {
        child.stderr.end(stderr);
        child.stdout.end();
        child.emit('close', code, signal);
      });
      return child;
    }) as unknown as typeof childProcess.spawn);
    return child;
  }

  it('streams blob output beyond execFile’s default buffer without a shell', async () => {
    const child = Object.assign(new EventEmitter(), {
      stdin: new PassThrough(), stdout: new PassThrough(), stderr: new PassThrough(), kill: jest.fn(),
    });
    const spawn = jest.spyOn(jest.requireActual<typeof childProcess>('node:child_process'), 'spawn').mockImplementation((() => {
      process.nextTick(() => {
        child.stdout.end(Buffer.alloc(2 * 1024 * 1024, 'x'));
        child.stderr.end();
        child.emit('close', 0, null);
      });
      return child;
    }) as unknown as typeof childProcess.spawn);
    let bytes = 0;
    await service['discoveryGit'](['cat-file', 'blob', oid], dir, Date.now() + 120_000, 'Blob', async (stdout) => {
      for await (const chunk of stdout) bytes += chunk.length;
    });
    expect(bytes).toBe(2 * 1024 * 1024);
    expect(spawn).toHaveBeenCalledWith('git', ['cat-file', 'blob', oid], expect.objectContaining({ shell: false }));
  });

  it('identifies clone timeout without leaking the git command or URL', async () => {
    fakeGit('sensitive remote URL', null, 'SIGKILL');
    const failure = await service['clone']('secret-url', undefined, dir, Date.now() + 120_000).catch((error) => error);
    expect(failure.message).toContain('Repo clone: zaman aşımına uğradı');
    expect(failure.message).not.toContain('secret-url');
    expect(failure.message).not.toContain('sensitive remote URL');
  });

  it.each([
    ['fatal: repository not found', 'Repo bulunamadı veya private repo için git erişimi yok.'],
    ['fatal: Remote branch absent not found in upstream origin', 'İstenen branch veya tag bulunamadı.'],
    ['fatal: unable to access remote: Could not resolve host', 'Git sunucusuna bağlanılamadı'],
  ])('identifies the failing clone step: %s', async (stderr, message) => {
    fakeGit(stderr, 128);
    await expect(service['clone']('secret-url', undefined, dir, Date.now() + 120_000)).rejects.toThrow(message);
  });

  it('surfaces an AI timeout instead of returning no candidates', async () => {
    jest.spyOn(global, 'fetch').mockRejectedValue(new DOMException('expired', 'TimeoutError'));
    await expect(service['classifyWithAi']([], { connection: null }))
      .rejects.toThrow('AI sınıflandırması zaman aşımına uğradı');
  });
});

describe('SkillImportService discovery process-tree deadline (fake git)', () => {
  it.each(['ESRCH', 'EPERM'])('falls back safely when group termination fails with %s without waiting for close', async (code) => {
    const child = Object.assign(new EventEmitter(), {
      pid: 12345,
      stdin: new PassThrough(), stdout: new PassThrough(), stderr: new PassThrough(), kill: jest.fn(),
    });
    jest.spyOn(jest.requireActual<typeof childProcess>('node:child_process'), 'spawn')
      .mockReturnValue(child as unknown as childProcess.ChildProcessWithoutNullStreams);
    const kill = jest.spyOn(process, 'kill').mockImplementation(() => {
      throw Object.assign(new Error('group unavailable'), { code });
    });
    try {
      const service = new SkillImportService({} as DrizzleDb);
      // Deliberately never emit close: the deadline must settle independently.
      await expect(service['discoveryGit'](['clone'], tmpdir(), Date.now() + 20, 'Discovery'))
        .rejects.toThrow('Discovery: zaman aşımına uğradı (120 sn).');
      expect(kill).toHaveBeenCalledWith(-child.pid, 'SIGKILL');
      expect(child.kill).toHaveBeenCalledWith('SIGKILL');
      expect(child.stdout.destroyed).toBe(true);
      expect(child.stderr.destroyed).toBe(true);
    } finally {
      jest.restoreAllMocks();
    }
  });

  it.each(['clone', 'ls-tree', 'cat-file'])('kills descendants and promptly rejects a timed-out %s', async (command) => {
    const dir = await mkdtemp(join(tmpdir(), 'amadeus-discovery-deadline-'));
    const script = join(dir, 'fake-git.cjs');
    const pidsFile = join(dir, 'pids.json');
    // git -> helper -> grandchild; all three hold the same stderr pipe.
    // The finite lifetime also makes the old implementation fail promptly.
    await writeFile(script, `
      const { spawn } = require('node:child_process');
      const { writeFileSync } = require('node:fs');
      const role = process.argv[2];
      if (role === 'grandchild') {
        writeFileSync(${JSON.stringify(pidsFile)}, JSON.stringify({ helper: process.ppid, grandchild: process.pid }));
      } else {
        spawn(process.execPath, [__filename, role === 'helper' ? 'grandchild' : 'helper'], {
          stdio: ['ignore', 'ignore', 2],
        });
      }
      setTimeout(() => process.exit(0), 2500);
    `);
    const actual = jest.requireActual<typeof childProcess>('node:child_process');
    const realSpawn = actual.spawn;
    let child: childProcess.ChildProcess | undefined;
    let pids: { helper: number; grandchild: number } | undefined;
    const spawn = jest.spyOn(actual, 'spawn').mockImplementation(((file, args, options) => {
      expect(file).toBe('git');
      child = realSpawn(process.execPath, [script, 'git'], options);
      return child;
    }) as typeof childProcess.spawn);
    const isAlive = (pid: number) => {
      try {
        process.kill(pid, 0);
        return true;
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === 'ESRCH') return false;
        throw error;
      }
    };
    try {
      const service = new SkillImportService({} as DrizzleDb);
      const started = Date.now();
      const deadlineMs = 400;
      const consume = command === 'clone' ? undefined : async (stdout: Readable) => {
        for await (const _chunk of stdout) { /* drain the simulated output */ }
      };
      const failure = await service['discoveryGit']([command], dir, started + deadlineMs, 'Discovery', consume)
        .catch((error: Error) => error);
      const elapsed = Date.now() - started;
      pids = JSON.parse(await readFile(pidsFile, 'utf8'));
      expect(failure).toBeInstanceOf(Error);
      expect((failure as Error).message).toBe('Discovery: zaman aşımına uğradı (120 sn).');
      expect(elapsed).toBeLessThan(deadlineMs + 200);
      expect(spawn).toHaveBeenCalledWith('git', [command], expect.objectContaining({ detached: true, shell: false }));
      // Allow the OS a brief scheduling window to reap the killed descendants.
      const reapedBy = Date.now() + 500;
      while ([child!.pid!, pids!.helper, pids!.grandchild].some(isAlive) && Date.now() < reapedBy) {
        await new Promise((resolve) => setTimeout(resolve, 10));
      }
      expect(isAlive(child!.pid!)).toBe(false);
      expect(isAlive(pids!.helper)).toBe(false);
      expect(isAlive(pids!.grandchild)).toBe(false);
    } finally {
      jest.restoreAllMocks();
      pids ??= await readFile(pidsFile, 'utf8').then(JSON.parse).catch(() => undefined);
      if (child?.pid) {
        try { process.kill(-child.pid, 'SIGKILL'); } catch { child.kill('SIGKILL'); }
      }
      for (const pid of [pids?.helper, pids?.grandchild]) {
        if (pid && isAlive(pid)) {
          try { process.kill(pid, 'SIGKILL'); } catch { /* already reaped */ }
        }
      }
      child?.stdout?.destroy();
      child?.stderr?.destroy();
      await rm(dir, { recursive: true, force: true });
    }
  });
});
