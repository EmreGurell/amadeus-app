// Keeps the backend's credentials out of the process's startup environment.
//
// On macOS any process of the same user can read another process's initial
// environment (sysctl kern.procargs2), and the agent command cage has no narrow
// rule that closes it. The kernel keeps that block as it was at exec time;
// assigning to process.env does not rewrite it. So when a secret is in the
// environment the process execs itself once with a clean environment, gets the
// secrets back through a 0600 file it deletes at once, and puts them into the
// in-process environment only. Code that reads process.env is unchanged, and
// the launchers need no change (old binary + new launcher and the reverse both
// work).
//
// Imported first from main.ts and free of side effects on import: only the
// call in secret-env-boot.ts acts. Node's own modules only, so nothing heavy
// loads before the exec.
//
// The hand-over file lives in <home>/.amadeus/run/secret-env, never somewhere an
// environment variable can point to: ~/.amadeus is closed to the agent command
// cage, and every component of the path is checked (a real directory, ours, not
// writable by others) before a secret is written or read.
import { randomBytes } from 'node:crypto';
import {
  closeSync,
  constants,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readdirSync,
  readFileSync,
  unlinkSync,
  writeFileSync,
  type Stats,
} from 'node:fs';
import { homedir } from 'node:os';
import { basename, dirname, join } from 'node:path';

export const SECRET_FILE_VAR = 'AMADEUS_SECRET_FILE';
export const REEXEC_VAR = 'AMADEUS_SECRET_REEXEC';
// Under the home directory; each component is checked, see ensureDir.
const SECRET_REL = ['.amadeus', 'run', 'secret-env'];

export function secretDirOf(home: string): string {
  return join(home, ...SECRET_REL);
}
// A file older than this was left by a crash between write and exec.
const STALE_MS = 60_000;

// Credentials that do not say so in their names, plus the Amadeus ones.
const NAMED_SECRETS = new Set([
  'AMADEUS_GATEWAY_TOKEN',
  'AMADEUS_TASKS_TOKEN',
  'AMADEUS_REVIEWER_TOKEN',
  'AMADEUS_LEGACY_TOKEN',
  'AMADEUS_OWNER_PASSWORD',
  'AMADEUS_OWNER_PASSWORD_HASH',
  'GITHUB_OAUTH_CLIENT_SECRET',
]);
// Say SECRET in their names but hold no credential.
const NOT_SECRET = new Set([
  'AMADEUS_SECRETS_DIR',
  SECRET_FILE_VAR,
  REEXEC_VAR,
]);

// The user's own provider keys (OPENAI_API_KEY ...) are out of scope on
// purpose: they already reach agent commands by design.
export function isSecretEnvName(name: string): boolean {
  if (NAMED_SECRETS.has(name)) return true;
  if (!name.startsWith('AMADEUS_') || NOT_SECRET.has(name)) return false;
  // A *_PATH names where a secret lives, not the secret.
  if (name.endsWith('_PATH')) return false;
  return /(JWT|SECRET|PASSWORD|TOKEN)/.test(name);
}

// Every environment name the source reads. A new read must be added here (the
// spec scans src and fails on a name that is not), and the choice is the point:
// a credential left out would stay in the startup environment.
export const ENV_CLASSIFICATION: Record<string, 'secret' | 'plain'> = {
  AMADEUS_GATEWAY_TOKEN: 'secret',
  AMADEUS_TASKS_TOKEN: 'secret',
  AMADEUS_REVIEWER_TOKEN: 'secret',
  AMADEUS_LEGACY_TOKEN: 'secret',
  AMADEUS_OWNER_PASSWORD: 'secret',
  AMADEUS_OWNER_PASSWORD_HASH: 'secret',
  GITHUB_OAUTH_CLIENT_SECRET: 'secret',
  // oauth-config.ts builds these from a provider prefix.
  AMADEUS_OAUTH_GOOGLE_CLIENT_SECRET: 'secret',
  AMADEUS_OAUTH_GITHUB_CLIENT_SECRET: 'secret',
  AMADEUS_OAUTH_GOOGLE_CLIENT_ID: 'plain',
  AMADEUS_OAUTH_GITHUB_CLIENT_ID: 'plain',
  GITHUB_OAUTH_CLIENT_ID: 'plain',
  AMADEUS_OWNER_USERNAME: 'plain',
  AMADEUS_APNS_ENV: 'plain',
  AMADEUS_APNS_KEY_ID: 'plain',
  AMADEUS_APNS_KEY_PATH: 'plain',
  AMADEUS_APNS_TEAM_ID: 'plain',
  AMADEUS_APNS_TOPIC: 'plain',
  AMADEUS_BIND_HOST: 'plain',
  AMADEUS_DASHBOARD_DB_PATH: 'plain',
  AMADEUS_DATA_DIR: 'plain',
  AMADEUS_DISCORD_TOKEN_PATH: 'plain',
  AMADEUS_GATEWAY_PROXY: 'plain',
  AMADEUS_GATEWAY_URL: 'plain',
  AMADEUS_GMAIL_API_BASE: 'plain',
  AMADEUS_GMAIL_CLIENT_PATH: 'plain',
  AMADEUS_GMAIL_OUTBOX: 'plain',
  AMADEUS_GMAIL_TOKEN_URL: 'secret',
  AMADEUS_GMAIL_TOKEN_PATH: 'plain',
  AMADEUS_LOCAL_OWNER_KEY_PATH: 'plain',
  AMADEUS_MARK_SVG: 'plain',
  AMADEUS_PHONE_HOST: 'plain',
  AMADEUS_PROJECT_SOURCES_DIR: 'plain',
  AMADEUS_PUBLIC_HOSTS: 'plain',
  AMADEUS_PUBLIC_URL: 'plain',
  AMADEUS_PUSH_APPROVALS: 'plain',
  AMADEUS_PUSH_NOTICES: 'plain',
  AMADEUS_PUSH_NOTICE_DELAY_SEC: 'plain',
  AMADEUS_PUSH_POLL_SEC: 'plain',
  AMADEUS_PUSH_UNWATCHED_SEC: 'plain',
  AMADEUS_PUSH_WATCHED_SEC: 'plain',
  AMADEUS_SECRETS_DIR: 'plain',
  AMADEUS_SECRET_FILE: 'plain',
  AMADEUS_SECRET_REEXEC: 'plain',
  NODE_ENV: 'plain',
  PORT: 'plain',
  JEST_WORKER_ID: 'plain',
};

// env without the classified secrets, for child processes that must not
// inherit them.
export function withoutSecretEnv(env: NodeJS.ProcessEnv): NodeJS.ProcessEnv {
  const out: NodeJS.ProcessEnv = {};
  for (const [name, value] of Object.entries(env)) {
    if (!isSecretEnvName(name)) out[name] = value;
  }
  return out;
}

export interface SecretEnvDeps {
  env: NodeJS.ProcessEnv;
  execPath: string;
  execArgv: string[];
  argv: string[];
  // process.execve; absent on Windows and on a Node without it.
  execve?: (file: string, args: string[], env: NodeJS.ProcessEnv) => void;
  // The home directory the secret directory sits under; a test passes a temp
  // directory here (a parameter, deliberately not an environment variable).
  homeDir: () => string | null;
  // The user id every path component must belong to.
  uid: () => number;
  log: (message: string) => void;
  exit: (code: number) => void;
  now: () => number;
}

export type SecretEnvOutcome =
  | 'disabled'
  | 'test'
  | 'restored'
  // The hand-over arrived but could not be read; the process was stopped.
  | 'fatal'
  | 'none'
  | 'unsupported'
  // The secret directory failed its checks; the old behaviour is kept.
  | 'unsafe'
  | 'failed'
  | 'reexec';

function realDeps(): SecretEnvDeps {
  const execve = (process as { execve?: SecretEnvDeps['execve'] }).execve;
  return {
    env: process.env,
    execPath: process.execPath,
    execArgv: process.execArgv,
    argv: process.argv,
    execve: typeof execve === 'function' ? execve.bind(process) : undefined,
    homeDir: () => homedir() || null,
    uid: () => process.getuid?.() ?? -1,
    log: (message) => process.stderr.write(`[secret-env] ${message}\n`),
    exit: (code) => process.exit(code),
    now: () => Date.now(),
  };
}

function tryLstat(path: string): Stats | null {
  try {
    return lstatSync(path);
  } catch {
    return null;
  }
}

// The secret directory, after checking every component from home down: a real
// directory (lstat, so a symbolic link fails), owned by uid, and not writable
// by group or others (home itself is only required to be ours). With create,
// missing components below home are made 0700. null when anything is off.
function ensureDir(deps: SecretEnvDeps, create: boolean): string | null {
  const home = deps.homeDir();
  if (home === null) return null;
  const uid = deps.uid();
  let at = home;
  let info = tryLstat(at);
  if (info === null || !info.isDirectory() || info.uid !== uid) return null;
  for (const part of SECRET_REL) {
    at = join(at, part);
    info = tryLstat(at);
    if (info === null) {
      if (!create) return null;
      try {
        mkdirSync(at, { mode: 0o700 });
      } catch {
        return null;
      }
      info = tryLstat(at);
    }
    if (
      info === null ||
      !info.isDirectory() ||
      info.uid !== uid ||
      (info.mode & 0o022) !== 0
    ) {
      return null;
    }
  }
  return info !== null && (info.mode & 0o077) === 0 ? at : null;
}

// A file left by a crash between write and exec.
function sweepStale(dir: string, now: number): void {
  let names: string[];
  try {
    names = readdirSync(dir);
  } catch {
    return;
  }
  for (const name of names) {
    const file = join(dir, name);
    try {
      const info = lstatSync(file);
      if (info.isFile() && now - info.mtimeMs > STALE_MS) unlinkSync(file);
    } catch {
      // Another instance removed it first.
    }
  }
}

// A hand-over that arrived but cannot be read: running on would mean a backend
// without its credentials that looks healthy, so the process stops. The message
// never carries a value.
function stop(deps: SecretEnvDeps, why: string): SecretEnvOutcome {
  deps.log(`${why}; sırlar yüklenemedi, süreç durduruluyor`);
  deps.exit(1);
  return 'fatal';
}

function restore(deps: SecretEnvDeps, file: string): SecretEnvOutcome {
  const { env } = deps;
  // Dropped first so this process can never be mistaken for one that still has
  // to hand secrets over.
  delete env[SECRET_FILE_VAR];
  const dir = ensureDir(deps, false);
  if (dir === null) return stop(deps, 'sır dizini güvenli değil');
  if (
    dirname(file) !== dir ||
    !/^[A-Za-z0-9._-]+\.json$/.test(basename(file))
  ) {
    return stop(deps, 'sır dosyası beklenen dizinin dışında');
  }
  let text: string;
  try {
    // O_NOFOLLOW: a symbolic link planted at the name is refused, not followed.
    const fd = openSync(file, constants.O_RDONLY | constants.O_NOFOLLOW);
    try {
      const info = fstatSync(fd);
      if (
        !info.isFile() ||
        info.uid !== deps.uid() ||
        (info.mode & 0o077) !== 0
      ) {
        return stop(deps, 'sır dosyası güvenli değil');
      }
      text = readFileSync(fd, 'utf8');
    } finally {
      closeSync(fd);
    }
  } catch {
    return stop(deps, 'sır dosyası okunamadı');
  } finally {
    try {
      unlinkSync(file);
    } catch {
      // Already gone.
    }
  }
  sweepStale(dir, deps.now());
  let count = 0;
  try {
    const values = JSON.parse(text) as Record<string, unknown>;
    for (const [name, value] of Object.entries(values)) {
      if (typeof value === 'string' && isSecretEnvName(name)) {
        env[name] = value;
        count++;
      }
    }
  } catch {
    return stop(deps, 'sır dosyası çözülemedi');
  }
  if (count === 0) return stop(deps, 'sır dosyası boş');
  deps.log(`${count} sır başlangıç ortamından süreç içi ortama taşındı`);
  return 'restored';
}

function secretsOf(env: NodeJS.ProcessEnv): Record<string, string> {
  const secrets: Record<string, string> = {};
  for (const [name, value] of Object.entries(env)) {
    if (value !== undefined && isSecretEnvName(name)) secrets[name] = value;
  }
  return secrets;
}

export function secureProcessEnvironment(
  deps: SecretEnvDeps = realDeps(),
): SecretEnvOutcome {
  const { env } = deps;
  if (env[REEXEC_VAR] === '0') return 'disabled';
  // Never exec under Jest or in a test run.
  if (env.NODE_ENV === 'test' || env.JEST_WORKER_ID !== undefined)
    return 'test';
  const handedOver = env[SECRET_FILE_VAR];
  if (handedOver !== undefined) {
    if (Object.keys(secretsOf(env)).length === 0) {
      return restore(deps, handedOver);
    }
    // Our own re-exec leaves no secret in the environment, so a marker beside
    // one came from outside. Drop it and re-exec as usual: the secrets still
    // leave the startup environment, and the next process finds a marker with
    // no secret next to it.
    delete env[SECRET_FILE_VAR];
    deps.log('dışarıdan gelen aktarım işaretçisi atıldı');
  }

  // Before the "no secrets" return: a start without secrets is also the one
  // that should clear what an earlier crash left. Only a directory that passed
  // the checks is swept, and it is never created here.
  const existing = ensureDir(deps, false);
  if (existing !== null) sweepStale(existing, deps.now());

  const secrets = secretsOf(env);
  if (Object.keys(secrets).length === 0) return 'none';
  if (deps.execve === undefined) {
    deps.log('process.execve yok; sırlar süreç ortamında kalıyor');
    return 'unsupported';
  }
  if (deps.homeDir() === null) {
    deps.log('ev dizini yok; sırlar süreç ortamında kalıyor');
    return 'unsupported';
  }
  const dir = ensureDir(deps, true);
  if (dir === null) {
    deps.log('sır dizini güvenli değil; sırlar süreç ortamında kalıyor');
    return 'unsafe';
  }
  const file = join(
    dir,
    `${process.pid}-${randomBytes(8).toString('hex')}.json`,
  );
  try {
    sweepStale(dir, deps.now());
    // O_EXCL | O_NOFOLLOW: never reuse or follow something already at the name.
    const fd = openSync(
      file,
      constants.O_WRONLY |
        constants.O_CREAT |
        constants.O_EXCL |
        constants.O_NOFOLLOW,
      0o600,
    );
    try {
      writeFileSync(fd, JSON.stringify(secrets));
    } finally {
      closeSync(fd);
    }
  } catch {
    deps.log('sır dosyası yazılamadı; sırlar süreç ortamında kalıyor');
    return 'failed';
  }
  const clean: NodeJS.ProcessEnv = {};
  for (const [name, value] of Object.entries(env)) {
    if (!isSecretEnvName(name)) clean[name] = value;
  }
  clean[SECRET_FILE_VAR] = file;
  try {
    deps.execve(
      deps.execPath,
      [deps.execPath, ...deps.execArgv, ...deps.argv.slice(1)],
      clean,
    );
  } catch {
    try {
      unlinkSync(file);
    } catch {
      // Nothing to remove.
    }
    deps.log(
      'temiz ortamla yeniden başlatılamadı; sırlar süreç ortamında kalıyor',
    );
    return 'failed';
  }
  return 'reexec';
}
