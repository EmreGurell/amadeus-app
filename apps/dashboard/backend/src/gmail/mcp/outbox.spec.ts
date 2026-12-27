import { execFileSync } from 'node:child_process';
import { linkSync, mkdirSync, mkdtempSync, rmSync, statSync, symlinkSync, truncateSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { GmailToolError } from './gmail-client';
import { checkFileName, ensureOutboxDir, listOutbox, loadOutboxFiles, outboxDir, OUTBOX_TOTAL_LIMIT } from './outbox';

jest.mock('node:fs', () => ({ ...jest.requireActual('node:fs') }));
// The mocked module is a plain object, so its functions can be spied on.
const fs = jest.requireMock('node:fs') as typeof import('node:fs');

const PNG =Buffer.concat([Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]), Buffer.from('rest-of-png')]);
const JPG = Buffer.concat([Buffer.from([0xff, 0xd8, 0xff, 0xe0]), Buffer.from('rest-of-jpg')]);
const PDF = Buffer.from('%PDF-1.7\nbody');
const MP4 = Buffer.concat([Buffer.from([0, 0, 0, 0x18]), Buffer.from('ftypisom'), Buffer.from('rest')]);
const MOV_OLD = Buffer.concat([Buffer.from([0, 0, 0, 0x08]), Buffer.from('wide'), Buffer.from('rest')]);

describe('outbox', () => {
  let root: string;
  let dir: string;
  const saved = process.env.AMADEUS_GMAIL_OUTBOX;
  const put = (name: string, data: Buffer | string = 'data') => writeFileSync(join(dir, name), data);
  const load = (...names: string[]) => loadOutboxFiles(names.map((name) => ({ name, inline: false })));
  const loadInline = (...names: string[]) => loadOutboxFiles(names.map((name) => ({ name, inline: true })));
  const refusal = (run: () => unknown): string => {
    try {
      run();
    } catch (error) {
      expect(error).toBeInstanceOf(GmailToolError);
      return (error as Error).message;
    }
    throw new Error('expected a refusal');
  };

  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'amadeus-outbox-'));
    dir = join(root, 'Ekler');
    mkdirSync(dir);
    process.env.AMADEUS_GMAIL_OUTBOX = dir;
  });

  afterEach(() => {
    jest.restoreAllMocks();
    rmSync(root, { recursive: true, force: true });
    if (saved === undefined) delete process.env.AMADEUS_GMAIL_OUTBOX;
    else process.env.AMADEUS_GMAIL_OUTBOX = saved;
  });

  describe('folder', () => {
    it('defaults to Documents/Amadeus Ekler and takes an absolute override, ignoring a relative one', () => {
      delete process.env.AMADEUS_GMAIL_OUTBOX;
      expect(outboxDir()).toMatch(/Documents[\\/]Amadeus Ekler$/);
      process.env.AMADEUS_GMAIL_OUTBOX = 'relative/dir';
      expect(outboxDir()).toMatch(/Documents[\\/]Amadeus Ekler$/);
      process.env.AMADEUS_GMAIL_OUTBOX = dir;
      expect(outboxDir()).toBe(dir);
    });

    it('creates a missing folder owner-only and leaves an existing one alone', () => {
      const fresh = join(root, 'a', 'Yeni Klasör');
      process.env.AMADEUS_GMAIL_OUTBOX = fresh;
      ensureOutboxDir();
      expect(statSync(fresh).mode & 0o777).toBe(0o700);
      fs.chmodSync(fresh, 0o750);
      ensureOutboxDir();
      expect(statSync(fresh).mode & 0o777).toBe(0o750);
    });

    it('refuses a folder that is itself a symlink, and a missing one', () => {
      const real = join(root, 'real');
      mkdirSync(real);
      writeFileSync(join(real, 'a.txt'), 'x');
      const link = join(root, 'link');
      symlinkSync(real, link);
      process.env.AMADEUS_GMAIL_OUTBOX = link;
      expect(refusal(() => load('a.txt'))).toBe('Ek klasörü sembolik bağ olamaz');
      expect(refusal(() => listOutbox())).toBe('Ek klasörü sembolik bağ olamaz');
      process.env.AMADEUS_GMAIL_OUTBOX = join(root, 'yok');
      expect(refusal(() => load('a.txt'))).toBe('Ek klasörü bulunamadı');
      expect(listOutbox()).toEqual({ exists: false, truncated: false, files: [] });
    });
  });

  describe('names', () => {
    it.each([
      ['a path with a separator', 'klasor/a.pdf'],
      ['a windows separator', 'klasor\\a.pdf'],
      ['a traversal', '../a.pdf'],
      ['dots inside', 'a..pdf'],
      ['a leading dot', '.gizli.pdf'],
      ['an absolute path', '/etc/passwd'],
      ['a control character', 'a\u0001.pdf'],
      ['a newline', 'a\n.pdf'],
      ['a NUL', 'a\u0000.pdf'],
      ['an empty name', ''],
      ['a name over 255 bytes', `${'a'.repeat(260)}.pdf`],
    ])('refuses %s', (_what, name) => {
      expect(refusal(() => load(name))).toMatch(/dosya adı|dosya adında/);
    });

    it('refuses names that are not strings and extensions that are not allowed', () => {
      expect(() => checkFileName(5, 'x')).toThrow(GmailToolError);
      put('run.sh', '#!/bin/sh');
      put('noext', 'x');
      put('a.PDF.exe', 'x');
      for (const name of ['run.sh', 'noext', 'a.PDF.exe']) expect(refusal(() => load(name))).toContain('bu dosya türü eklenemez');
    });

    it('takes only png, jpg and jpeg as inline images', () => {
      put('a.pdf', PDF);
      put('b.png', PNG);
      expect(refusal(() => loadInline('a.pdf'))).toContain('yalnız png, jpg, jpeg');
      expect(loadInline('b.png')).toHaveLength(1);
    });

    it('says a missing file is missing and refuses the same file twice, even across attachment and inline', () => {
      put('a.png', PNG);
      expect(refusal(() => load('yok.pdf'))).toContain('dosya ek klasöründe yok');
      expect(refusal(() => load('a.png', 'a.png'))).toBe('Aynı dosya iki kez verilemez');
      expect(refusal(() => loadOutboxFiles([{ name: 'a.png', inline: false }, { name: 'a.png', inline: true }]))).toBe('Aynı dosya iki kez verilemez');
    });

    it('matches a name by Unicode normalisation (NFD on disk, NFC from the model)', () => {
      const nfd = 'Rapor çğış özet.pdf'.normalize('NFD');
      const nfc = nfd.normalize('NFC');
      put(nfd, PDF);
      const [file] = load(nfc);
      expect(file.name).toBe(nfc);
      expect(file.data.equals(PDF)).toBe(true);
    });

    it('refuses a name that matches two directory entries', () => {
      put('ö.pdf', PDF);
      const real = fs.readdirSync;
      jest.spyOn(fs, 'readdirSync').mockImplementation(((path: import('node:fs').PathLike, ...rest: unknown[]) =>
        String(path) === dir ? ['ö.pdf'.normalize('NFC'), 'ö.pdf'.normalize('NFD')] : (real as (...a: unknown[]) => unknown)(path, ...rest)) as typeof fs.readdirSync);
      expect(refusal(() => load('ö.pdf'))).toContain('birden fazla dosya var');
    });
  });

  describe('file checks', () => {
    it('refuses a symlink to a file, inside or outside the folder', () => {
      writeFileSync(join(root, 'secret.txt'), 'gizli');
      symlinkSync(join(root, 'secret.txt'), join(dir, 'link.txt'));
      put('real.txt', 'x');
      symlinkSync(join(dir, 'real.txt'), join(dir, 'inner.txt'));
      expect(refusal(() => load('link.txt'))).toContain('sembolik bağ olamaz');
      expect(refusal(() => load('inner.txt'))).toContain('sembolik bağ olamaz');
    });

    it('refuses a hard link, so a file from elsewhere cannot be passed off as one of the outbox', () => {
      writeFileSync(join(root, 'secret.txt'), 'gizli');
      linkSync(join(root, 'secret.txt'), join(dir, 'kopya.txt'));
      expect(refusal(() => load('kopya.txt'))).toContain('sabit bağı olan dosya eklenemez');
    });

    it('refuses an empty file, a directory and a FIFO (without hanging on the open)', () => {
      put('bos.txt', '');
      mkdirSync(join(dir, 'klasor.txt'));
      execFileSync('mkfifo', [join(dir, 'boru.txt')]);
      expect(refusal(() => load('bos.txt'))).toContain('dosya boş');
      expect(refusal(() => load('klasor.txt'))).toContain('düz bir dosya olmalı');
      expect(refusal(() => load('boru.txt'))).toContain('düz bir dosya olmalı');
    });

    it('checks magic bytes for png, jpg, jpeg, pdf, mp4 and mov', () => {
      for (const name of ['a.png', 'b.jpg', 'c.jpeg', 'd.pdf', 'e.mp4', 'f.mov']) {
        put(name, 'bu bir metin, resim ya da video degil');
        expect(refusal(() => load(name))).toContain('içeriği uzantısına uymuyor');
      }
      put('a.png', JPG);
      expect(refusal(() => load('a.png'))).toContain('içeriği uzantısına uymuyor');
      put('d.pdf', PNG);
      expect(refusal(() => load('d.pdf'))).toContain('içeriği uzantısına uymuyor');
    });

    it('accepts the real thing for every checked type, and types without a check', () => {
      put('a.png', PNG);
      put('b.jpg', JPG);
      put('c.jpeg', JPG);
      put('d.pdf', PDF);
      put('e.mp4', MP4);
      put('f.mov', MP4);
      put('g.mov', MOV_OLD);
      for (const name of ['h.docx', 'i.pptx', 'j.xlsx', 'k.txt', 'l.md', 'm.csv', 'n.zip']) put(name, 'icerik');
      const files = load('a.png', 'b.jpg', 'c.jpeg', 'd.pdf', 'e.mp4', 'f.mov', 'g.mov', 'h.docx', 'i.pptx', 'j.xlsx', 'k.txt', 'l.md', 'm.csv', 'n.zip');
      expect(files.map((f) => f.mime)).toEqual([
        'image/png', 'image/jpeg', 'image/jpeg', 'application/pdf', 'video/mp4', 'video/quicktime', 'video/quicktime',
        'application/vnd.openxmlformats-officedocument.wordprocessingml.document',
        'application/vnd.openxmlformats-officedocument.presentationml.presentation',
        'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
        'text/plain', 'text/markdown', 'text/csv', 'application/zip',
      ]);
      expect(files[0].data.equals(PNG)).toBe(true);
      expect(files[0].size).toBe(PNG.length);
    });

    it('names the total and the limit when the files together are too large, and reads nothing', () => {
      for (const name of ['a.zip', 'b.zip']) {
        writeFileSync(join(dir, name), '');
        truncateSync(join(dir, name), 9_500_000);
      }
      expect(refusal(() => load('a.zip', 'b.zip'))).toBe('Dosyaların toplamı 19 MB, sınır 18 MB; hiçbir şey gönderilmedi');
      expect(load('a.zip')).toHaveLength(1);
      expect(OUTBOX_TOTAL_LIMIT).toBe(18_000_000);
    });

    it('opens with O_NOFOLLOW and reads from the same descriptor it checked', () => {
      put('a.txt', 'merhaba');
      const open = jest.spyOn(fs, 'openSync');
      const read = jest.spyOn(fs, 'readSync');
      const fstat = jest.spyOn(fs, 'fstatSync');
      load('a.txt');
      const flags = open.mock.calls[0][1] as number;
      expect(flags & fs.constants.O_NOFOLLOW).toBe(fs.constants.O_NOFOLLOW);
      const fd = open.mock.results[0].value as number;
      expect(fstat.mock.calls[0][0]).toBe(fd);
      expect(read.mock.calls[0][0]).toBe(fd);
    });
  });

  describe('gmail_outbox_files listing', () => {
    it('says which files can be attached and why not, without listing folders', () => {
      put('ok.pdf', PDF);
      put('bozuk.png', 'png degil');
      put('script.sh', 'x');
      put('bos.txt', '');
      mkdirSync(join(dir, 'alt'));
      symlinkSync(join(root, 'ok-disarida'), join(dir, 'bag.txt'));
      const listing = listOutbox();
      expect(listing.exists).toBe(true);
      const byName = Object.fromEntries(listing.files.map((f) => [f.name, f]));
      expect(byName['ok.pdf']).toEqual({ name: 'ok.pdf', size: PDF.length, can_attach: true });
      expect(byName['bozuk.png']).toMatchObject({ can_attach: false, reason: 'dosya içeriği uzantısına uymuyor' });
      expect(byName['script.sh']).toMatchObject({ can_attach: false });
      expect(byName['bos.txt']).toMatchObject({ can_attach: false, reason: 'dosya boş' });
      expect(byName['bag.txt']).toMatchObject({ can_attach: false, reason: 'sembolik bağ olamaz' });
      expect(byName['alt']).toBeUndefined();
    });
  });
});
