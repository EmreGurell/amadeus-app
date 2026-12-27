import { closeSync, constants, fstatSync, lstatSync, mkdirSync, openSync, readdirSync, readSync, type Stats } from 'node:fs';
import { homedir } from 'node:os';
import { isAbsolute, join, resolve } from 'node:path';
import { GmailToolError } from './gmail-client';
import { CONTROL_CHARS, HIDDEN_CHARS, stripControl } from './mime';

// The one folder a bot may attach files from. Everything here is written to resist a hostile mail that talks the
// bot into leaking a file: only plain names inside this folder, no links of any kind, and every check is made on
// the file descriptor that is then read, so the file cannot be swapped between the check and the read.

// Decimal megabytes on purpose: 18 MB raw becomes about 24.7 MB of base64 lines, still below Gmail's 25 MB.
export const OUTBOX_TOTAL_LIMIT = 18_000_000;
export const MAX_ATTACHMENTS = 5;
export const MAX_INLINE_IMAGES = 3;
const NAME_MAX_BYTES = 255;
const LIST_CAP = 200;
const HEAD_BYTES = 16;

const OFFICE = 'application/vnd.openxmlformats-officedocument';

type FileKind = { mime: string; magic?: (head: Buffer) => boolean };

const startsWith = (head: Buffer, bytes: number[], offset = 0) =>
  head.length >= offset + bytes.length && bytes.every((b, i) => head[offset + i] === b);
const ascii = (text: string) => [...text].map((c) => c.charCodeAt(0));
const isJpeg = (head: Buffer) => startsWith(head, [0xff, 0xd8, 0xff]);
// ISO base media files carry "ftyp" at byte 4. Old QuickTime .mov files may start with another top-level atom.
const isFtyp = (head: Buffer) => startsWith(head, ascii('ftyp'), 4);
const QUICKTIME_ATOMS = ['moov', 'mdat', 'wide', 'free', 'skip', 'pnot'];
const isQuickTime = (head: Buffer) => isFtyp(head) || QUICKTIME_ATOMS.some((atom) => startsWith(head, ascii(atom), 4));

export const FILE_TYPES: Record<string, FileKind> = {
  mp4: { mime: 'video/mp4', magic: isFtyp },
  mov: { mime: 'video/quicktime', magic: isQuickTime },
  pdf: { mime: 'application/pdf', magic: (head) => startsWith(head, ascii('%PDF-')) },
  png: { mime: 'image/png', magic: (head) => startsWith(head, [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]) },
  jpg: { mime: 'image/jpeg', magic: isJpeg },
  jpeg: { mime: 'image/jpeg', magic: isJpeg },
  docx: { mime: `${OFFICE}.wordprocessingml.document` },
  pptx: { mime: `${OFFICE}.presentationml.presentation` },
  xlsx: { mime: `${OFFICE}.spreadsheetml.sheet` },
  txt: { mime: 'text/plain' },
  md: { mime: 'text/markdown' },
  csv: { mime: 'text/csv' },
  zip: { mime: 'application/zip' },
};
const INLINE_EXTENSIONS = ['png', 'jpg', 'jpeg'];

export type OutboxFile = { name: string; size: number; mime: string; data: Buffer };
export type OutboxRequest = { name: string; inline: boolean };

function fail(message: string): never {
  throw new GmailToolError(message);
}

export function formatMb(bytes: number): string {
  return `${Number((bytes / 1_000_000).toFixed(1))} MB`.replace('.', ',');
}

export function outboxDir(): string {
  const configured = process.env.AMADEUS_GMAIL_OUTBOX?.trim();
  if (configured) {
    const expanded = configured.startsWith('~/') ? join(homedir(), configured.slice(2)) : configured;
    if (isAbsolute(expanded)) return resolve(expanded);
  }
  return join(homedir(), 'Documents', 'Amadeus Ekler');
}

// Creates the folder (owner only) when it is absent. An existing folder is left exactly as it is.
export function ensureOutboxDir(): void {
  mkdirSync(outboxDir(), { recursive: true, mode: 0o700 });
}

// Only a bare file name is accepted: no separators, no "..", no leading dot, no control characters.
export function checkFileName(raw: unknown, label: string): string {
  if (typeof raw !== 'string' || raw === '' || Buffer.byteLength(raw, 'utf8') > NAME_MAX_BYTES) {
    fail(`${label}: geçerli bir dosya adı olmalı`);
  }
  if (CONTROL_CHARS.test(raw)) fail(`${label}: dosya adında kontrol karakteri olamaz`);
  if (HIDDEN_CHARS.test(raw)) fail(`${label}: dosya adında görünmez karakter olamaz`);
  if (/[\\/]/.test(raw) || raw.includes('..') || raw.startsWith('.')) {
    fail(`${label}: yalnız dosya adı verilebilir (klasör, "..", nokta ile başlama yok)`);
  }
  return raw;
}

function extensionOf(name: string): string {
  const dot = name.lastIndexOf('.');
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : '';
}

function checkExtension(name: string, label: string, inline: boolean): FileKind {
  const ext = extensionOf(name);
  const kind = FILE_TYPES[ext];
  if (!kind) fail(`${label}: bu dosya türü eklenemez (${Object.keys(FILE_TYPES).join(', ')})`);
  if (inline && !INLINE_EXTENSIONS.includes(ext)) fail(`${label}: mail içine yalnız png, jpg, jpeg görseller konabilir`);
  return kind;
}

// The folder itself must be a real directory, not a link to one.
function checkedDir(dir: string): Stats {
  let stat: Stats;
  try {
    stat = lstatSync(dir);
  } catch {
    fail('Ek klasörü bulunamadı');
  }
  if (stat.isSymbolicLink()) fail('Ek klasörü sembolik bağ olamaz');
  if (!stat.isDirectory()) fail('Ek klasörü bir klasör değil');
  return stat;
}

function unchangedDir(dir: string, before: Stats): void {
  let now: Stats | null = null;
  try {
    now = lstatSync(dir);
  } catch {
    // handled below
  }
  if (!now || now.isSymbolicLink() || now.dev !== before.dev || now.ino !== before.ino) {
    fail('Ek klasörü okunurken değişti, hiçbir şey gönderilmedi');
  }
}

// Same name after Unicode normalisation: macOS may store NFD while the model writes NFC.
function matchEntry(entries: string[], name: string, label: string): string {
  const wanted = name.normalize('NFC');
  const found = entries.filter((entry) => entry.normalize('NFC') === wanted);
  if (found.length === 0) fail(`${label}: dosya ek klasöründe yok`);
  if (found.length > 1) fail(`${label}: bu adla birden fazla dosya var, hangisi olduğu belirsiz`);
  return found[0];
}

type Opened = { fd: number; size: number };

// O_NOFOLLOW refuses a link as the last path part; O_NONBLOCK keeps a FIFO from hanging the open. Every check
// after that is on the descriptor itself (fstat), and the bytes are read from that same descriptor.
function openRegular(dir: string, entry: string, label: string): Opened {
  if (constants.O_NOFOLLOW === undefined) fail('Bu sistemde dosya eki desteklenmiyor');
  let fd: number;
  try {
    fd = openSync(join(dir, entry), constants.O_RDONLY | constants.O_NOFOLLOW | (constants.O_NONBLOCK ?? 0));
  } catch (error) {
    const code = (error as NodeJS.ErrnoException).code;
    if (code === 'ELOOP') fail(`${label}: sembolik bağ olamaz`);
    if (code === 'ENOENT') fail(`${label}: dosya ek klasöründe yok`);
    fail(`${label}: dosya açılamadı`);
  }
  try {
    const stat = fstatSync(fd);
    if (!stat.isFile()) fail(`${label}: düz bir dosya olmalı`);
    if (stat.nlink !== 1) fail(`${label}: sabit bağı olan dosya eklenemez`);
    if (stat.size === 0) fail(`${label}: dosya boş`);
    return { fd, size: stat.size };
  } catch (error) {
    closeSync(fd);
    throw error;
  }
}

function readFrom(fd: number, length: number, label: string): Buffer {
  const buffer = Buffer.allocUnsafe(length);
  let offset = 0;
  while (offset < length) {
    const count = readSync(fd, buffer, offset, length - offset, null);
    if (count === 0) fail(`${label}: dosya okunurken kısaldı`);
    offset += count;
  }
  return buffer;
}

function checkMagic(kind: FileKind, head: Buffer, label: string): void {
  if (kind.magic && !kind.magic(head)) fail(`${label}: dosya içeriği uzantısına uymuyor`);
}

// Opens, checks and reads every requested file. Nothing is returned unless all of them pass.
export function loadOutboxFiles(requests: OutboxRequest[]): OutboxFile[] {
  if (requests.length === 0) return [];
  const dir = outboxDir();
  const before = checkedDir(dir);
  let entries: string[];
  try {
    entries = readdirSync(dir);
  } catch {
    fail('Ek klasörü okunamadı');
  }
  const planned = requests.map((request) => {
    // The label reaches the model, so it carries a short control-free copy of the name.
    const shown = stripControl(request.name).slice(0, 60);
    const label = `${request.inline ? 'inline_images' : 'attachments'} "${shown}"`;
    const name = checkFileName(request.name, label);
    const kind = checkExtension(name, label, request.inline);
    return { name, kind, label, entry: matchEntry(entries, name, label) };
  });
  if (new Set(planned.map((p) => p.entry)).size !== planned.length) fail('Aynı dosya iki kez verilemez');

  const opened: Opened[] = [];
  try {
    for (const item of planned) opened.push(openRegular(dir, item.entry, item.label));
    const total = opened.reduce((sum, file) => sum + file.size, 0);
    if (total > OUTBOX_TOTAL_LIMIT) {
      fail(`Dosyaların toplamı ${formatMb(total)}, sınır ${formatMb(OUTBOX_TOTAL_LIMIT)}; hiçbir şey gönderilmedi`);
    }
    const files = planned.map((item, index): OutboxFile => {
      const { fd, size } = opened[index];
      const data = readFrom(fd, size, item.label);
      checkMagic(item.kind, data.subarray(0, HEAD_BYTES), item.label);
      return { name: item.name, size, mime: item.kind.mime, data };
    });
    unchangedDir(dir, before);
    return files;
  } finally {
    for (const file of opened) closeSync(file.fd);
  }
}

export type OutboxListing = {
  exists: boolean;
  truncated: boolean;
  files: { name: string; size: number; can_attach: boolean; reason?: string }[];
};

// Which files in the folder could be attached right now. Uses the very same checks as loadOutboxFiles.
export function listOutbox(): OutboxListing {
  const dir = outboxDir();
  let entries: string[];
  try {
    checkedDir(dir);
    entries = readdirSync(dir);
  } catch (error) {
    if (error instanceof GmailToolError && error.message === 'Ek klasörü bulunamadı') {
      return { exists: false, truncated: false, files: [] };
    }
    throw error;
  }
  entries.sort();
  const files: OutboxListing['files'] = [];
  let truncated = false;
  for (const entry of entries) {
    let stat: Stats;
    try {
      stat = lstatSync(join(dir, entry));
    } catch {
      continue;
    }
    if (stat.isDirectory()) continue;
    if (files.length >= LIST_CAP) {
      truncated = true;
      break;
    }
    const name = entry.normalize('NFC');
    try {
      const label = 'dosya';
      checkFileName(entry, label);
      const kind = checkExtension(entry, label, false);
      const { fd, size } = openRegular(dir, entry, label);
      try {
        if (size > OUTBOX_TOTAL_LIMIT) fail(`${label}: tek başına ${formatMb(OUTBOX_TOTAL_LIMIT)} sınırını aşıyor`);
        checkMagic(kind, readFrom(fd, Math.min(size, HEAD_BYTES), label), label);
        files.push({ name, size, can_attach: true });
      } finally {
        closeSync(fd);
      }
    } catch (error) {
      const reason = error instanceof GmailToolError ? error.message.replace(/^[^:]*: /, '') : 'okunamadı';
      files.push({ name, size: stat.isFile() ? stat.size : 0, can_attach: false, reason });
    }
  }
  return { exists: true, truncated, files };
}
