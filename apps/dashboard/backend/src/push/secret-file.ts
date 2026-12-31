import { HttpException, HttpStatus } from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import {
  closeSync,
  constants,
  existsSync,
  fstatSync,
  lstatSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  statSync,
  unlinkSync,
  writeSync,
} from 'node:fs';
import { join } from 'node:path';

// Shared by the Telegram and Apple channels: one safe way to keep a secret as
// a 0600 file under the secrets directory. Content never reaches a message.

function lstatOrNull(path: string): ReturnType<typeof lstatSync> | null {
  try {
    return lstatSync(path);
  } catch {
    return null;
  }
}

// Windows has no owner/group/other bits: Node reports 0666 for every writable
// file there, and the user's profile folder is closed to other accounts by its
// own rules. Checking the bits would refuse every secret.
export function openToOthers(
  mode: number,
  platform: NodeJS.Platform = process.platform,
): boolean {
  return platform !== 'win32' && (mode & 0o077) !== 0;
}

// The secret is born private: the directory must not be open to others, the
// temp file is created exclusively (O_EXCL), without following a symlink
// (O_NOFOLLOW) and with mode 0600 at creation, under a name nobody can guess;
// only then it replaces the target. A target that is a symlink is refused.
export function writeSecretFile(
  dir: string,
  name: string,
  content: string,
): void {
  if (!existsSync(dir)) {
    mkdirSync(dir, { recursive: true, mode: 0o700 });
  }
  const dirStat = statSync(dir);
  if (!dirStat.isDirectory() || openToOthers(dirStat.mode)) {
    throw new HttpException(
      'Gizli bilgi dizininin izinleri başkalarına açık; yazma reddedildi. Dizin izinlerini yalnız sahibine aç (700).',
      HttpStatus.INTERNAL_SERVER_ERROR,
    );
  }
  const target = join(dir, name);
  if (lstatOrNull(target)?.isSymbolicLink()) {
    throw new HttpException(
      'Gizli bilgi dosyası bir sembolik bağ; yazma reddedildi.',
      HttpStatus.INTERNAL_SERVER_ERROR,
    );
  }
  const temp = `${target}.${randomBytes(8).toString('hex')}.tmp`;
  const fd = openSync(
    temp,
    constants.O_WRONLY |
      constants.O_CREAT |
      constants.O_EXCL |
      (constants.O_NOFOLLOW ?? 0),
    0o600,
  );
  try {
    writeSync(fd, content);
  } catch (error) {
    closeSync(fd);
    unlinkSync(temp);
    throw error;
  }
  closeSync(fd);
  try {
    renameSync(temp, target);
  } catch (error) {
    unlinkSync(temp);
    throw error;
  }
}

export function removeSecretFile(dir: string, name: string): void {
  const target = join(dir, name);
  // lstat, not exists: a dangling symlink there is removed as a link, never
  // followed.
  if (lstatOrNull(target)) unlinkSync(target);
}

// null: no file. Throws 'unsafe' for a symlink or a file open to others, after
// calling onUnsafe (the caller logs one line; the content never leaves here).
// Opens without following a symlink and checks the mode on the open file (no
// swap between check and read).
export function readSecretFile(
  dir: string,
  name: string,
  onUnsafe: () => void,
): string | null {
  const path = join(dir, name);
  const link = lstatOrNull(path);
  if (!link) return null;
  let fd: number | undefined;
  try {
    if (link.isSymbolicLink()) throw new Error('unsafe');
    fd = openSync(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0));
    const stat = fstatSync(fd);
    if (!stat.isFile() || openToOthers(stat.mode)) {
      throw new Error('unsafe');
    }
    return readFileSync(fd, 'utf8');
  } catch (error) {
    onUnsafe();
    throw error;
  } finally {
    if (fd !== undefined) closeSync(fd);
  }
}
