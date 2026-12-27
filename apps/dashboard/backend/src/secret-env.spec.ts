import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  statSync,
  symlinkSync,
  utimesSync,
  writeFileSync,
} from 'node:fs';
import { tmpdir } from 'node:os';
import { join, relative, resolve } from 'node:path';
import {
  ENV_CLASSIFICATION,
  REEXEC_VAR,
  SECRET_FILE_VAR,
  isSecretEnvName,
  secretDirOf,
  secureProcessEnvironment,
  withoutSecretEnv,
  type SecretEnvDeps,
} from './secret-env';

// Fake values only.
const FAKE_GW = 'fake-gateway-token-1a2b3c';
const FAKE_GH = 'fake-github-secret-4d5e6f';

// What the real code creates: <home>/.amadeus/run/secret-env, 0700.
function privateDir(home: string): string {
  let at = home;
  for (const part of ['.amadeus', 'run', 'secret-env']) {
    at = join(at, part);
    mkdirSync(at, { mode: 0o700 });
  }
  return at;
}

function fixture(env: NodeJS.ProcessEnv, over: Partial<SecretEnvDeps> = {}) {
  // A temp directory stands in for the home directory: the one test-only way
  // to move the secret directory (a parameter, never an environment variable).
  const home = mkdtempSync(join(tmpdir(), 'secret-env-spec-'));
  const calls: { file: string; args: string[]; env: NodeJS.ProcessEnv }[] = [];
  const logs: string[] = [];
  const exits: number[] = [];
  const deps: SecretEnvDeps = {
    env: { ...env },
    execPath: '/fake/node',
    execArgv: ['--max-old-space-size=512'],
    argv: ['/fake/node', '/app/dist/main.js', '--flag'],
    execve: (file, args, e) => {
      calls.push({ file, args, env: e });
    },
    homeDir: () => home,
    uid: () => process.getuid?.() ?? 0,
    log: (m) => logs.push(m),
    exit: (code) => {
      exits.push(code);
    },
    now: () => Date.now(),
    ...over,
  };
  return { deps, home, dir: secretDirOf(home), calls, logs, exits };
}

describe('secureProcessEnvironment', () => {
  it('does nothing when no secret is in the environment', () => {
    const f = fixture({ PATH: '/bin', OPENAI_API_KEY: 'user-owned' });
    expect(secureProcessEnvironment(f.deps)).toBe('none');
    expect(f.calls).toHaveLength(0);
    expect(f.logs).toHaveLength(0);
  });

  it('re-execs with a clean environment and hands the secrets over in a 0600 file', () => {
    const f = fixture({
      PATH: '/bin',
      AMADEUS_GATEWAY_TOKEN: FAKE_GW,
      GITHUB_OAUTH_CLIENT_SECRET: FAKE_GH,
      AMADEUS_PUBLIC_URL: 'https://x.example',
    });
    expect(secureProcessEnvironment(f.deps)).toBe('reexec');
    expect(f.calls).toHaveLength(1);
    const call = f.calls[0];
    expect(call.file).toBe('/fake/node');
    expect(call.args).toEqual([
      '/fake/node',
      '--max-old-space-size=512',
      '/app/dist/main.js',
      '--flag',
    ]);
    expect(Object.keys(call.env)).not.toContain('AMADEUS_GATEWAY_TOKEN');
    expect(Object.keys(call.env)).not.toContain('GITHUB_OAUTH_CLIENT_SECRET');
    expect(JSON.stringify(call.env)).not.toContain(FAKE_GW);
    expect(call.env.PATH).toBe('/bin');
    expect(call.env.AMADEUS_PUBLIC_URL).toBe('https://x.example');
    const file = call.env[SECRET_FILE_VAR] as string;
    expect(file.startsWith(f.dir)).toBe(true);
    expect(statSync(file).mode & 0o777).toBe(0o600);
    expect(statSync(f.dir).mode & 0o777).toBe(0o700);
    expect(JSON.parse(readFileSync(file, 'utf8'))).toEqual({
      AMADEUS_GATEWAY_TOKEN: FAKE_GW,
      GITHUB_OAUTH_CLIENT_SECRET: FAKE_GH,
    });
    expect(f.logs.join('\n')).not.toMatch(/fake-|AMADEUS_GATEWAY_TOKEN/);
    // The process's own environment object is left alone: only the new one is clean.
    expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
  });

  it('the re-executed process restores the secrets in-process and deletes the file at once', () => {
    const parent = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW });
    secureProcessEnvironment(parent.deps);
    const childEnv = parent.calls[0].env;
    const child = fixture(childEnv, { homeDir: () => parent.home });
    expect(secureProcessEnvironment(child.deps)).toBe('restored');
    expect(child.calls).toHaveLength(0);
    expect(child.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
    expect(child.deps.env[SECRET_FILE_VAR]).toBeUndefined();
    expect(existsSync(childEnv[SECRET_FILE_VAR] as string)).toBe(false);
  });

  it('refuses a secret file outside the private directory and stops the process', () => {
    const outside = join(mkdtempSync(join(tmpdir(), 'elsewhere-')), 'x.json');
    writeFileSync(outside, JSON.stringify({ AMADEUS_GATEWAY_TOKEN: FAKE_GW }), {
      mode: 0o600,
    });
    const f = fixture({ [SECRET_FILE_VAR]: outside });
    privateDir(f.home);
    expect(secureProcessEnvironment(f.deps)).toBe('fatal');
    expect(f.exits).toEqual([1]);
    expect(f.calls).toHaveLength(0);
    expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBeUndefined();
    expect(f.deps.env[SECRET_FILE_VAR]).toBeUndefined();
    expect(existsSync(outside)).toBe(true);
    expect(f.logs.join('\n')).not.toContain(FAKE_GW);
  });

  it('a missing secret file stops the process instead of running without secrets', () => {
    const f = fixture({});
    privateDir(f.home);
    f.deps.env[SECRET_FILE_VAR] = join(f.dir, 'gone.json');
    expect(secureProcessEnvironment(f.deps)).toBe('fatal');
    expect(f.exits).toEqual([1]);
    expect(f.calls).toHaveLength(0);
    expect(f.logs).toHaveLength(1);
  });

  it('a marker next to a secret is forged: it is dropped and the normal re-exec runs', () => {
    const f = fixture({
      AMADEUS_GATEWAY_TOKEN: FAKE_GW,
      [SECRET_FILE_VAR]: '/tmp/planted.json',
    });
    expect(secureProcessEnvironment(f.deps)).toBe('reexec');
    expect(f.exits).toEqual([]);
    expect(f.calls).toHaveLength(1);
    const env = f.calls[0].env;
    expect(JSON.stringify(env)).not.toContain(FAKE_GW);
    expect(env[SECRET_FILE_VAR]).not.toBe('/tmp/planted.json');
    expect((env[SECRET_FILE_VAR] as string).startsWith(f.dir)).toBe(true);
    // The process that follows sees a marker with no secret next to it: no loop.
    const child = fixture(env, { homeDir: () => f.home });
    expect(secureProcessEnvironment(child.deps)).toBe('restored');
    expect(child.calls).toHaveLength(0);
    expect(child.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
  });

  describe('the hand-over directory', () => {
    function unsafe(f: ReturnType<typeof fixture>) {
      expect(secureProcessEnvironment(f.deps)).toBe('unsafe');
      expect(f.calls).toHaveLength(0);
      expect(f.logs).toHaveLength(1);
      expect(f.logs[0]).not.toContain(FAKE_GW);
      expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
    }

    it('is not used when a component is a symbolic link', () => {
      for (const link of [
        '.amadeus',
        '.amadeus/run',
        '.amadeus/run/secret-env',
      ]) {
        const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW });
        const target = mkdtempSync(join(tmpdir(), 'link-target-'));
        const parts = link.split('/');
        let at = f.home;
        for (const part of parts.slice(0, -1)) {
          at = join(at, part);
          mkdirSync(at, { mode: 0o700 });
        }
        symlinkSync(target, join(at, parts[parts.length - 1]));
        unsafe(f);
        expect(readdirSync(target)).toEqual([]);
      }
    });

    it('is not used when a component belongs to someone else', () => {
      const f = fixture(
        { AMADEUS_GATEWAY_TOKEN: FAKE_GW },
        { uid: () => (process.getuid?.() ?? 0) + 1 },
      );
      privateDir(f.home);
      unsafe(f);
    });

    it('is not used when a parent is writable by others', () => {
      const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW });
      privateDir(f.home);
      chmodSync(join(f.home, '.amadeus', 'run'), 0o777);
      unsafe(f);
    });

    it('is created 0700 all the way down when missing', () => {
      const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW });
      expect(secureProcessEnvironment(f.deps)).toBe('reexec');
      for (const rel of [
        '.amadeus',
        '.amadeus/run',
        '.amadeus/run/secret-env',
      ]) {
        expect(statSync(join(f.home, rel)).mode & 0o777).toBe(0o700);
      }
    });

    it('the child refuses a symbolic-link file, a nested path and a loose mode', () => {
      const outside = join(mkdtempSync(join(tmpdir(), 'elsewhere-')), 'x.json');
      writeFileSync(
        outside,
        JSON.stringify({ AMADEUS_GATEWAY_TOKEN: FAKE_GW }),
        {
          mode: 0o600,
        },
      );
      const cases: Record<string, (dir: string) => string> = {
        link: (dir) => {
          const link = join(dir, 'link.json');
          symlinkSync(outside, link);
          return link;
        },
        nested: (dir) => {
          mkdirSync(join(dir, 'sub'), { mode: 0o700 });
          const nested = join(dir, 'sub', 'a.json');
          writeFileSync(
            nested,
            JSON.stringify({ AMADEUS_GATEWAY_TOKEN: FAKE_GW }),
            {
              mode: 0o600,
            },
          );
          return nested;
        },
        loose: (dir) => {
          const loose = join(dir, 'loose.json');
          writeFileSync(
            loose,
            JSON.stringify({ AMADEUS_GATEWAY_TOKEN: FAKE_GW }),
            {
              mode: 0o600,
            },
          );
          chmodSync(loose, 0o644);
          return loose;
        },
      };
      for (const [name, make] of Object.entries(cases)) {
        const f = fixture({});
        f.deps.env[SECRET_FILE_VAR] = make(privateDir(f.home));
        expect([name, secureProcessEnvironment(f.deps)]).toEqual([
          name,
          'fatal',
        ]);
        expect(f.exits).toEqual([1]);
        expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBeUndefined();
      }
      expect(existsSync(outside)).toBe(true);
    });

    it('the child refuses when the directory itself became a symbolic link', () => {
      const f = fixture({});
      const target = mkdtempSync(join(tmpdir(), 'link-target-'));
      const file = join(target, 'a.json');
      writeFileSync(file, JSON.stringify({ AMADEUS_GATEWAY_TOKEN: FAKE_GW }), {
        mode: 0o600,
      });
      mkdirSync(join(f.home, '.amadeus', 'run'), {
        recursive: true,
        mode: 0o700,
      });
      symlinkSync(target, f.dir);
      f.deps.env[SECRET_FILE_VAR] = join(f.dir, 'a.json');
      expect(secureProcessEnvironment(f.deps)).toBe('fatal');
      expect(f.exits).toEqual([1]);
      expect(existsSync(file)).toBe(true);
    });
  });

  it('restores only names classified as secret', () => {
    const f = fixture({});
    const dir = privateDir(f.home);
    const file = join(dir, 'a.json');
    writeFileSync(
      file,
      JSON.stringify({ PATH: '/evil', AMADEUS_TASKS_TOKEN: 't' }),
      {
        mode: 0o600,
      },
    );
    f.deps.env[SECRET_FILE_VAR] = file;
    secureProcessEnvironment(f.deps);
    expect(f.deps.env.PATH).toBeUndefined();
    expect(f.deps.env.AMADEUS_TASKS_TOKEN).toBe('t');
  });

  it('a file without any classified secret stops the child (garbled hand-over)', () => {
    for (const body of ['not json', JSON.stringify({ PATH: '/evil' })]) {
      const f = fixture({});
      const file = join(privateDir(f.home), 'a.json');
      writeFileSync(file, body, { mode: 0o600 });
      f.deps.env[SECRET_FILE_VAR] = file;
      expect(secureProcessEnvironment(f.deps)).toBe('fatal');
      expect(f.exits).toEqual([1]);
      expect(existsSync(file)).toBe(false);
    }
  });

  it('is a no-op under Jest or NODE_ENV=test even with secrets present', () => {
    const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW, NODE_ENV: 'test' });
    expect(secureProcessEnvironment(f.deps)).toBe('test');
    const g = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW, JEST_WORKER_ID: '1' });
    expect(secureProcessEnvironment(g.deps)).toBe('test');
    expect(f.calls.length + g.calls.length).toBe(0);
  });

  it('has a kill switch', () => {
    const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW, [REEXEC_VAR]: '0' });
    expect(secureProcessEnvironment(f.deps)).toBe('disabled');
    expect(f.calls).toHaveLength(0);
  });

  it('without execve it keeps the old behaviour and says so once', () => {
    const f = fixture(
      { AMADEUS_GATEWAY_TOKEN: FAKE_GW },
      { execve: undefined },
    );
    expect(secureProcessEnvironment(f.deps)).toBe('unsupported');
    expect(f.logs).toHaveLength(1);
    expect(f.logs[0]).not.toContain(FAKE_GW);
    expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
  });

  it('without a home directory there is nowhere to hand over: no exec, one log line', () => {
    const f = fixture(
      { AMADEUS_GATEWAY_TOKEN: FAKE_GW },
      { homeDir: () => null },
    );
    expect(secureProcessEnvironment(f.deps)).toBe('unsupported');
    expect(f.logs).toHaveLength(1);
  });

  it('a failing execve removes the file and leaves the environment', () => {
    const f = fixture(
      { AMADEUS_GATEWAY_TOKEN: FAKE_GW },
      {
        execve: () => {
          throw new Error('EACCES');
        },
      },
    );
    expect(secureProcessEnvironment(f.deps)).toBe('failed');
    expect(readdirSync(f.dir)).toEqual([]);
    expect(f.deps.env.AMADEUS_GATEWAY_TOKEN).toBe(FAKE_GW);
    expect(f.logs).toHaveLength(1);
    expect(f.logs[0]).not.toContain(FAKE_GW);
  });

  it('sweeps stale secret files, keeps fresh ones', () => {
    const f = fixture({ AMADEUS_GATEWAY_TOKEN: FAKE_GW });
    const dir = privateDir(f.home);
    const stale = join(dir, 'stale.json');
    const fresh = join(dir, 'fresh.json');
    writeFileSync(stale, '{}', { mode: 0o600 });
    writeFileSync(fresh, '{}', { mode: 0o600 });
    const old = new Date(Date.now() - 10 * 60_000);
    utimesSync(stale, old, old);
    chmodSync(dir, 0o700);
    secureProcessEnvironment(f.deps);
    expect(existsSync(stale)).toBe(false);
    expect(existsSync(fresh)).toBe(true);
  });
  it('a start with no secrets still sweeps stale files left by a crash', () => {
    const f = fixture({});
    const dir = privateDir(f.home);
    const stale = join(dir, 'stale.json');
    const fresh = join(dir, 'fresh.json');
    writeFileSync(stale, '{}', { mode: 0o600 });
    writeFileSync(fresh, '{}', { mode: 0o600 });
    const old = new Date(Date.now() - 10 * 60_000);
    utimesSync(stale, old, old);
    chmodSync(dir, 0o700);
    expect(secureProcessEnvironment(f.deps)).toBe('none');
    expect(existsSync(stale)).toBe(false);
    expect(existsSync(fresh)).toBe(true);
  });

  it('a start with no secrets does not sweep an unsafe directory', () => {
    const f = fixture({});
    const dir = privateDir(f.home);
    const stale = join(dir, 'stale.json');
    writeFileSync(stale, '{}', { mode: 0o600 });
    const old = new Date(Date.now() - 10 * 60_000);
    utimesSync(stale, old, old);
    chmodSync(dir, 0o777);
    expect(secureProcessEnvironment(f.deps)).toBe('none');
    expect(existsSync(stale)).toBe(true);
  });
});

describe('withoutSecretEnv', () => {
  it('drops classified secrets and keeps everything else', () => {
    const out = withoutSecretEnv({
      PATH: '/bin',
      AMADEUS_GATEWAY_TOKEN: 'x',
      GITHUB_OAUTH_CLIENT_SECRET: 'y',
      OPENAI_API_KEY: 'user',
    });
    expect(out).toEqual({ PATH: '/bin', OPENAI_API_KEY: 'user' });
  });
});

// What the source reads from an environment object, by name, and what it
// reads in a way no name can be recovered from.
function scanEnvReads(text: string): { names: Set<string>; dynamic: string[] } {
  const names = new Set<string>();
  const dynamic: string[] = [];
  for (const m of text.matchAll(/\benv\.([A-Z][A-Z0-9_]*)/g)) names.add(m[1]);
  for (const m of text.matchAll(/\benv\[\s*['"]([A-Z][A-Z0-9_]*)['"]\s*\]/g))
    names.add(m[1]);
  for (const m of text.matchAll(
    /\{([^{}]*)\}\s*=\s*(?:process\.)?env\b(?!\.)/g,
  )) {
    for (const part of m[1].split(',')) {
      const piece = part.trim();
      if (piece === '') continue;
      if (piece.startsWith('...')) {
        dynamic.push('rest destructuring');
        continue;
      }
      const name = piece.split(/[:=]/)[0].trim();
      if (/^[A-Z][A-Z0-9_]*$/.test(name)) names.add(name);
    }
  }
  if (/\benv\[\s*(?!['"][A-Z][A-Z0-9_]*['"]\s*\])/.test(text))
    dynamic.push('indexed read');
  if (/\.\.\.\s*(?:process\.)?env\b/.test(text)) dynamic.push('spread');
  if (
    /Object\.(?:entries|keys|values|assign)\(\s*(?:[\w.{}]+\s*,\s*)?(?:process\.)?env\b/.test(
      text,
    )
  )
    dynamic.push('whole-object walk');
  return { names, dynamic };
}

// A new process.env read must be classified before it ships: a credential that
// is not on the list would stay in the startup environment.
describe('classification lock', () => {
  const srcDir = resolve(__dirname);
  function sources(dir: string, out: string[] = []): string[] {
    for (const entry of readdirSync(dir, { withFileTypes: true })) {
      const p = join(dir, entry.name);
      if (entry.isDirectory()) sources(p, out);
      else if (p.endsWith('.ts') && !p.endsWith('.spec.ts')) out.push(p);
    }
    return out;
  }

  // Reads the scan cannot name. Each is either the mechanism itself or not
  // process.env at all; anything else must use a literal name (which the table
  // then classifies) or be added here with a reason.
  const DYNAMIC_ALLOWED: Record<string, string> = {
    'secret-env.ts':
      'the hand-over mechanism: walks the whole environment on purpose',
    'auth/oauth-config.ts':
      'indexes by a provider prefix; the four AMADEUS_OAUTH_* names it can build are in the table',
    'skills/skill-secrets.service.ts':
      "indexes a skill's own env config map, not process.env",
    'plugins/plugin-mcp.ts':
      "walks a connection's own env config map, not process.env",
    'plugins/plugin-source.ts':
      'the environment for git: withoutSecretEnv first, then GIT_* dropped',
  };

  it('every environment name the source reads is classified', () => {
    const found = new Map<string, string>();
    const dynamic: string[] = [];
    // Other literals (DI tokens, messages) only matter when they look like a
    // credential name.
    const literal = /['"`](AMADEUS_[A-Z0-9_]*[A-Z0-9])['"`]/g;
    for (const file of sources(srcDir)) {
      const text = readFileSync(file, 'utf8');
      const rel = relative(srcDir, file);
      const scan = scanEnvReads(text);
      for (const name of scan.names) found.set(name, file);
      if (scan.dynamic.length > 0 && !(rel in DYNAMIC_ALLOWED)) {
        dynamic.push(`${rel}: ${scan.dynamic.join(', ')}`);
      }
      for (const m of text.matchAll(literal)) {
        if (/(JWT|SECRET|PASSWORD|TOKEN)/.test(m[1])) found.set(m[1], file);
      }
    }
    expect(found.size).toBeGreaterThan(10);
    const missing = [...found].filter(
      ([name]) => !(name in ENV_CLASSIFICATION),
    );
    expect(missing.map(([n, f]) => `${n} (${f})`)).toEqual([]);
    expect(dynamic).toEqual([]);
  });

  it('the allowed dynamic reads still exist (a stale exception hides nothing)', () => {
    for (const rel of Object.keys(DYNAMIC_ALLOWED)) {
      const scan = scanEnvReads(readFileSync(join(srcDir, rel), 'utf8'));
      expect([rel, scan.dynamic.length > 0]).toEqual([rel, true]);
    }
  });

  describe('the scanner', () => {
    it('sees destructured names', () => {
      const scan = scanEnvReads(
        'const { AMADEUS_NEW_TOKEN, PORT: port, HOME = "x" } = process.env;',
      );
      expect([...scan.names].sort()).toEqual([
        'AMADEUS_NEW_TOKEN',
        'HOME',
        'PORT',
      ]);
      expect(scan.dynamic).toEqual([]);
    });
    it('sees an env parameter destructured too', () => {
      const scan = scanEnvReads('const { A_B } = env;');
      expect([...scan.names]).toEqual(['A_B']);
    });
    it('flags a rest element, a variable index, a spread and a whole-object walk', () => {
      for (const code of [
        'const { PORT, ...rest } = process.env;',
        'const v = process.env[name];',
        'const v = env[`${prefix}_X`];',
        'const copy = { ...process.env, A: 1 };',
        'for (const [k, v] of Object.entries(process.env)) {}',
        'const copy = Object.assign({}, process.env);',
      ]) {
        expect([code, scanEnvReads(code).dynamic.length > 0]).toEqual([
          code,
          true,
        ]);
      }
    });
    it('does not flag literal reads', () => {
      const scan = scanEnvReads(
        "const a = process.env.PORT; const b = env['AMADEUS_X'];",
      );
      expect(scan.dynamic).toEqual([]);
      expect([...scan.names].sort()).toEqual(['AMADEUS_X', 'PORT']);
    });
  });

  it('the table agrees with isSecretEnvName', () => {
    for (const [name, kind] of Object.entries(ENV_CLASSIFICATION)) {
      expect([name, isSecretEnvName(name)]).toEqual([name, kind === 'secret']);
    }
  });

  it('a name that looks like a credential cannot be filed as plain by accident', () => {
    const looksSecret = /(JWT|SECRET|PASSWORD|TOKEN)/;
    const allowedPlain = new Set([
      'AMADEUS_SECRETS_DIR',
      'AMADEUS_SECRET_FILE',
      'AMADEUS_SECRET_REEXEC',
      'AMADEUS_DISCORD_TOKEN_PATH',
      'AMADEUS_GMAIL_TOKEN_PATH',
    ]);
    for (const [name, kind] of Object.entries(ENV_CLASSIFICATION)) {
      if (kind === 'plain' && looksSecret.test(name)) {
        expect(allowedPlain.has(name)).toBe(true);
      }
    }
  });

  it('the names the task named are secrets', () => {
    for (const name of [
      'AMADEUS_GATEWAY_TOKEN',
      'AMADEUS_TASKS_TOKEN',
      'GITHUB_OAUTH_CLIENT_SECRET',
      'AMADEUS_OWNER_PASSWORD',
      'AMADEUS_OWNER_PASSWORD_HASH',
      'AMADEUS_OAUTH_GOOGLE_CLIENT_SECRET',
      'AMADEUS_FUTURE_JWT_KEY',
    ]) {
      expect([name, isSecretEnvName(name)]).toEqual([name, true]);
    }
  });
});
