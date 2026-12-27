// Getting a plugin package onto disk. Nothing from the package is ever run:
// git runs with hooks and submodules off, folders are copied file by file.
import { BadRequestException } from '@nestjs/common';
import { spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { constants } from 'node:fs';
import { lstat, mkdir, open, readdir, readlink, realpath, rm, stat, writeFile } from 'node:fs/promises';
import { homedir } from 'node:os';
import { basename, dirname, isAbsolute, join, relative, resolve, sep } from 'node:path';
import { withoutSecretEnv } from '../secret-env';

export const MAX_PACKAGE_BYTES = 50 * 1024 * 1024;
export const MAX_PACKAGE_FILES = 5_000;
const MAX_PACKAGE_DIRS = 5_000;
export const GIT_TIMEOUT_MS = 60_000;
const MAX_CLONE_BYTES = 200 * 1024 * 1024;
const SIZE_POLL_MS = 2_000;

export type PluginSource =
  | { kind: 'git'; url: string; ref: string | null; subdir: string | null; label: string }
  | { kind: 'folder'; path: string; label: string };

export type GitRunner = (
  args: string[],
  options: { cwd: string; env: NodeJS.ProcessEnv; timeoutMs: number; signal?: AbortSignal },
) => Promise<string>;

export interface PackageFile {
  path: string; // relative to the package root, "/" separated
  executable: boolean;
  data: Buffer;
}

export interface SymlinkNote {
  path: string;
  outside: boolean;
}

const reject = (message: string): never => {
  throw new BadRequestException(message);
};

// Format (Cf: zero width, bidi controls, BOM), line and paragraph separators,
// private use, and the C1 controls.
const HIDDEN_CHARS = /[\p{Cf}\p{Zl}\p{Zp}\p{Co}\u0080-\u009f\u007f]/u;

// "https://host/repo.git#<ref>:<subdir>" (both parts optional), or an
// absolute / "~/" folder path. Everything else is refused.
export function parsePluginSource(input: unknown): PluginSource {
  if (typeof input !== 'string' || !input.trim()) return reject('source boş olamaz');
  const source = input.trim();
  if (source.length > 2048 || /[\x00-\x1f]/.test(source)) return reject('Geçersiz kaynak adresi.');
  if (source.startsWith('-')) return reject('Kaynak "-" ile başlayamaz.');

  if (/^https:\/\//i.test(source)) {
    const hash = source.indexOf('#');
    const url = hash === -1 ? source : source.slice(0, hash);
    const fragment = hash === -1 ? '' : source.slice(hash + 1);
    let parsed: URL;
    try {
      parsed = new URL(url);
    } catch {
      return reject('Geçersiz https adresi.');
    }
    if (parsed.username || parsed.password) return reject('Adres kullanıcı adı ya da parola içeremez.');
    // Hidden and bidi characters make an address read as another one (H8.2-4;
    // the gateway's ParsePluginInstallSource refuses them too, one shared
    // table of examples), and a host with a letter outside ASCII is a lookalike.
    if (HIDDEN_CHARS.test(input)) return reject('Adres görünmez ya da denetim karakteri içeremez.');
    // The URL parser would turn such a host into punycode, so the host is read as written.
    const authority = url.slice(url.indexOf('//') + 2).split(/[/?#]/, 1)[0];
    // "https://@host" parses to an empty user name, so the "@" itself is looked for.
    if (authority.includes('@')) return reject('Adres kullanıcı adı ya da parola içeremez.');
    if (/[^\x00-\x7f]/.test(authority)) return reject('Adres yalnız ASCII bir host içerebilir.');
    if (/\s/.test(url)) return reject('Geçersiz https adresi.');
    // Query strings carry tokens, and the address is shown and stored.
    if (url.includes('?')) return reject('Adres sorgu parametresi içeremez.');
    const colon = fragment.indexOf(':');
    const ref = (colon === -1 ? fragment : fragment.slice(0, colon)) || null;
    let subdir = (colon === -1 ? '' : fragment.slice(colon + 1)) || null;
    if (ref && (!/^[A-Za-z0-9._/+-]+$/.test(ref) || ref.startsWith('-') || ref.includes('..'))) {
      return reject('Geçersiz dal, etiket ya da sha.');
    }
    if (subdir) {
      if (isAbsolute(subdir) || subdir.includes('\\') || subdir.split('/').includes('..')) {
        return reject('Alt klasör ".." ya da mutlak yol içeremez.');
      }
      subdir = subdir.split('/').filter((part) => part && part !== '.').join('/') || null;
    }
    return { kind: 'git', url, ref, subdir, label: source };
  }

  const path = source.startsWith('~/') ? join(homedir(), source.slice(2)) : source;
  if (!isAbsolute(path) || source.split('/').includes('..')) {
    return reject('Yalnız https:// git adresi ya da tam klasör yolu verilebilir.');
  }
  return { kind: 'folder', path: resolve(path), label: resolve(path) };
}

export const runGit: GitRunner = (args, { cwd, env, timeoutMs, signal }) =>
  new Promise((done, fail) => {
    // Own process group, so helpers git spawns die with it.
    const child = spawn('git', args, { cwd, env, detached: true, shell: false, stdio: ['ignore', 'pipe', 'ignore'] });
    let out = '';
    child.stdout.on('data', (chunk: Buffer) => {
      out = (out + chunk.toString('utf8')).slice(0, 4096);
    });
    const stop = (reason: string) => {
      try {
        process.kill(-child.pid!, 'SIGKILL');
      } catch {
        child.kill('SIGKILL');
      }
      child.stdout.destroy();
      fail(new Error(reason));
    };
    const timer = setTimeout(() => stop('timeout'), timeoutMs);
    if (signal?.aborted) stop('aborted');
    else signal?.addEventListener('abort', () => stop('aborted'), { once: true });
    child.on('error', (error) => {
      clearTimeout(timer);
      fail(error);
    });
    child.on('close', (code) => {
      clearTimeout(timer);
      if (code === 0) done(out);
      else fail(new Error(`git exit ${code}`));
    });
  });

function gitEnv(): NodeJS.ProcessEnv {
  const env = withoutSecretEnv(process.env);
  for (const name of Object.keys(env)) {
    if (name.startsWith('GIT_')) delete env[name];
  }
  // Set for git only; the backend itself never reads these. No user or system
  // config: a filter or credential helper there would run on a package's say.
  return {
    ...env,
    GIT_CONFIG_GLOBAL: '/dev/null',
    GIT_CONFIG_SYSTEM: '/dev/null',
    GIT_CONFIG_NOSYSTEM: '1',
    GIT_ATTR_NOSYSTEM: '1',
    GIT_LFS_SKIP_SMUDGE: '1',
    GIT_TERMINAL_PROMPT: '0',
  };
}

const GIT_SAFETY = [
  '-c', 'core.hooksPath=/dev/null',
  '-c', 'core.attributesFile=/dev/null',
  '-c', 'core.fsmonitor=false',
  '-c', 'credential.helper=',
  '-c', 'protocol.allow=never',
  '-c', 'protocol.https.allow=always',
  '-c', 'protocol.file.allow=never',
  '-c', 'protocol.ext.allow=never',
];

// cloneRepo leaves a checkout without .git in dir and returns its commit.
export async function cloneRepo(
  source: Extract<PluginSource, { kind: 'git' }>,
  dir: string,
  git: GitRunner,
  sizePollMs = SIZE_POLL_MS,
): Promise<string> {
  const deadline = Date.now() + GIT_TIMEOUT_MS;
  const env = gitEnv();
  await mkdir(dir, { recursive: true });
  const tooLarge = new AbortController();
  const measure = async () => {
    if ((await treeSize(dir)) > MAX_CLONE_BYTES) tooLarge.abort();
    if (tooLarge.signal.aborted) throw new Error('too large');
  };
  let measuring = false;
  const poll = setInterval(() => {
    if (measuring) return;
    measuring = true;
    void measure()
      .catch(() => {})
      .finally(() => (measuring = false));
  }, sizePollMs);
  const run = async (args: string[]) => {
    const timeoutMs = deadline - Date.now();
    if (timeoutMs <= 0) throw new Error('timeout');
    const out = await git([...GIT_SAFETY, ...args], { cwd: dir, env, timeoutMs, signal: tooLarge.signal });
    // A download can finish between two polls.
    await measure();
    return out;
  };
  try {
    if (source.ref) {
      // init + fetch takes a branch, a tag or a full sha alike.
      await run(['init', '--quiet']);
      await run(['fetch', '--depth', '1', '--no-recurse-submodules', '--quiet', '--', source.url, source.ref]);
      await run(['checkout', '--quiet', '--detach', 'FETCH_HEAD']);
    } else {
      await run(['clone', '--depth', '1', '--no-recurse-submodules', '--quiet', '--', source.url, dir]);
    }
    const commit = (await run(['rev-parse', 'HEAD'])).trim();
    if (!/^[0-9a-f]{40}([0-9a-f]{24})?$/.test(commit)) throw new Error('no commit');
    await rm(join(dir, '.git'), { recursive: true, force: true });
    return commit;
  } catch (error) {
    // Raw git errors can carry URLs; keep them out of the response.
    if (tooLarge.signal.aborted) return reject('Depo çok büyük.');
    return reject(
      error instanceof Error && error.message === 'timeout'
        ? 'Git işlemi zaman aşımına uğradı (60 sn).'
        : 'Depo alınamadı: adresi, dal / etiket adını ve erişimi kontrol et. Özel depolar henüz desteklenmiyor; depoyu indirip klasör yolunu ver.',
    );
  } finally {
    clearInterval(poll);
  }
}

// Apparent size of everything under path; links count as themselves.
async function treeSize(path: string): Promise<number> {
  const info = await lstat(path).catch(() => null);
  if (!info) return 0;
  if (!info.isDirectory()) return info.size;
  let total = 0;
  for (const name of await readdir(path).catch(() => [] as string[])) total += await treeSize(join(path, name));
  return total;
}

const inside = (root: string, path: string) => {
  const rel = relative(root, path);
  return !(rel === '..' || rel.startsWith(`..${sep}`) || isAbsolute(rel));
};

// assertFolderAllowed refuses roots that hold more than a package: "/", the
// home directory and everything above it, hidden directories under home, and
// the backend's own data. Directories are compared by inode, so links and
// letter case do not get around it.
export async function assertFolderAllowed(path: string, home: string, protectedDirs: string[]): Promise<void> {
  const real = await realpath(path).catch(() => reject('Klasör bulunamadı.'));
  const id = async (at: string) => {
    const info = await stat(at).catch(() => null);
    return info ? `${info.dev}:${info.ino}` : null;
  };
  const ancestors = (from: string) => {
    const chain = [from];
    for (let at = from; at !== dirname(at); ) chain.push((at = dirname(at)));
    return chain;
  };
  const refuse = () => reject('Bu klasör eklenti kaynağı olamaz; paketin kendi klasörünü ver.');
  const chain = ancestors(real);
  const ids = await Promise.all(chain.map(id));
  const aboveHome = await Promise.all(ancestors(await realpath(home).catch(() => home)).map(id));
  const guarded = await Promise.all(protectedDirs.map(id));

  if (real === dirname(real) || aboveHome.includes(ids[0])) refuse();
  if (ids.some((own) => own !== null && guarded.includes(own))) refuse();
  const depth = ids.indexOf(aboveHome[0]);
  if (depth > 0 && chain.slice(0, depth).some((at) => basename(at).startsWith('.'))) refuse();
}

export function assertLocalRequest(fromThisComputer: boolean): void {
  if (!fromThisComputer) reject('Klasörden kurulum yalnız bu bilgisayardaki uygulamadan yapılabilir.');
}

// readRegularFile reads through one descriptor, so what was checked is what is
// read: a link swapped in fails with ELOOP, anything else but a file is null.
export async function readRegularFile(
  path: string,
  budget: number,
): Promise<{ data: Buffer; executable: boolean } | null> {
  const handle = await open(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
  try {
    const info = await handle.stat();
    if (!info.isFile()) return null;
    if (info.size > budget) reject('Paket en çok 50 MiB olabilir.');
    const data = Buffer.alloc(info.size);
    let at = 0;
    while (at < data.length) {
      const { bytesRead } = await handle.read(data, at, data.length - at, at);
      if (bytesRead === 0) break;
      at += bytesRead;
    }
    return { data: data.subarray(0, at), executable: (info.mode & 0o111) !== 0 };
  } finally {
    await handle.close();
  }
}

// resolvePackageRoot walks subdir one real directory at a time, no links.
export async function resolvePackageRoot(base: string, subdir: string | null): Promise<string> {
  let at = base;
  for (const part of ['', ...(subdir ? subdir.split('/') : [])]) {
    at = part ? join(at, part) : at;
    const info = await lstat(at).catch(() => null);
    if (!info?.isDirectory()) return reject('Klasör bulunamadı.');
  }
  return at;
}

// readPackage reads every regular file under root within the limits.
// Symbolic links are never followed; .git is skipped.
export async function readPackage(root: string): Promise<{ files: PackageFile[]; links: SymlinkNote[] }> {
  const files: PackageFile[] = [];
  const links: SymlinkNote[] = [];
  const realRoot = await realpath(root);
  let bytes = 0;
  let dirs = 0;
  const walk = async (rel: string): Promise<void> => {
    const entries = await readdir(join(root, rel), { withFileTypes: true });
    entries.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
    for (const entry of entries) {
      if (entry.name === '.git') continue;
      const path = rel ? `${rel}/${entry.name}` : entry.name;
      const absolute = join(root, path);
      if (entry.isSymbolicLink()) {
        const target = await realpath(absolute).catch(async () =>
          resolve(dirname(join(realRoot, path)), await readlink(absolute)),
        );
        links.push({ path, outside: !inside(realRoot, target) });
      } else if (entry.isDirectory()) {
        if (++dirs > MAX_PACKAGE_DIRS) reject(`Paket en çok ${MAX_PACKAGE_DIRS} klasör içerebilir.`);
        await walk(path);
      } else if (entry.isFile()) {
        if (files.length >= MAX_PACKAGE_FILES) reject(`Paket en çok ${MAX_PACKAGE_FILES} dosya içerebilir.`);
        const file = await readRegularFile(absolute, MAX_PACKAGE_BYTES - bytes);
        if (!file) continue;
        bytes += file.data.length;
        files.push({ path, ...file });
      }
    }
  };
  await walk('');
  return { files, links };
}

export async function writePackage(dir: string, files: PackageFile[]): Promise<void> {
  await mkdir(dir, { recursive: true });
  for (const file of files) {
    const target = join(dir, file.path);
    await mkdir(dirname(target), { recursive: true });
    await writeFile(target, file.data, { flag: 'wx' });
  }
}

export function packageDigest(files: PackageFile[]): string {
  const list = files
    .map((f) => [f.path, createHash('sha256').update(f.data).digest('hex')])
    .sort(([a], [b]) => (a < b ? -1 : 1));
  return createHash('sha256').update(JSON.stringify(list)).digest('hex');
}
