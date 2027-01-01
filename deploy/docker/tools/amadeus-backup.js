// Consistent backup / verify / restore of the Amadeus data volumes. It runs
// inside the backend image (the `backup` service in prod.compose.yml), where
// better-sqlite3 is already installed, so the host needs no sqlite3 binary.
// Driven by backup.sh and restore.sh; the archive goes over stdout / stdin so
// the host never has to share file ownership with the container.
//
//   node amadeus-backup.js backup  > archive.tar   # while the stack runs
//   node amadeus-backup.js verify  < archive.tar   # check, change nothing
//   node amadeus-backup.js restore < archive.tar   # stack must be stopped
//
// SQLite files are copied with the online backup API (a consistent snapshot
// even while the gateway and backend write, WAL included) and every copy is
// checked with PRAGMA integrity_check. Everything else is copied as is.
// Progress goes to stderr, never to stdout (that is the archive), and no file
// content is ever printed.
'use strict';

const crypto = require('node:crypto');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const Database = require('better-sqlite3');

// Archive root -> where it lives in the container.
const ROOTS = { data: '/data', gateway: '/gateway' };
// Re-creatable, large, or live checkouts: not part of the backup and left
// alone by a restore. (Worktrees and the vault clone are rebuilt from their
// git remotes.)
const EXCLUDED = new Set([
  'gateway/work', 'gateway/vault-clone', 'gateway/browser',
  'gateway/home/.cache', 'gateway/home/.npm', 'gateway/home/go',
]);
const MANIFEST = 'MANIFEST.json';
const SQLITE_MAGIC = 'SQLite format 3\0';

const log = (msg) => process.stderr.write(`${msg}\n`);
const fail = (msg) => {
  log(`HATA: ${msg}`);
  process.exit(1);
};

function isSqlite(file) {
  if (!file.endsWith('.db')) return false;
  const fd = fs.openSync(file, 'r');
  try {
    const buf = Buffer.alloc(16);
    fs.readSync(fd, buf, 0, 16, 0);
    return buf.toString('latin1') === SQLITE_MAGIC;
  } finally {
    fs.closeSync(fd);
  }
}

function sha256(file) {
  const hash = crypto.createHash('sha256');
  const fd = fs.openSync(file, 'r');
  try {
    const buf = Buffer.alloc(1 << 20);
    for (;;) {
      const n = fs.readSync(fd, buf, 0, buf.length, null);
      if (n === 0) break;
      hash.update(buf.subarray(0, n));
    }
  } finally {
    fs.closeSync(fd);
  }
  return hash.digest('hex');
}

// integrity_check plus the row count of every table, so a restore can be
// compared with the live database at a glance.
function inspectDb(file) {
  const db = new Database(file, { fileMustExist: true });
  try {
    const verdict = db.pragma('integrity_check').map((r) => r.integrity_check);
    const tables = {};
    const names = db
      .prepare("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
      .all();
    for (const { name } of names) {
      try {
        tables[name] = db.prepare(`SELECT count(*) AS n FROM "${name.replace(/"/g, '""')}"`).get().n;
      } catch {
        tables[name] = null; // virtual table whose module is not loaded here
      }
    }
    return { ok: verdict.length === 1 && verdict[0] === 'ok', verdict: verdict.join('; '), tables };
  } finally {
    db.close();
  }
}

async function copyTree(src, dst, rel, onFile) {
  fs.mkdirSync(dst, { recursive: true });
  // A mount point (the archive root) keeps its own mode; nested directories
  // keep theirs (.secrets and friends are 0700).
  if (rel.includes('/')) fs.chmodSync(dst, fs.statSync(src).mode & 0o777);
  for (const entry of fs.readdirSync(src, { withFileTypes: true })) {
    const childRel = `${rel}/${entry.name}`;
    if (EXCLUDED.has(childRel)) continue;
    const from = path.join(src, entry.name);
    const to = path.join(dst, entry.name);
    if (entry.isDirectory()) {
      await copyTree(from, to, childRel, onFile);
    } else if (entry.isSymbolicLink()) {
      fs.symlinkSync(fs.readlinkSync(from), to);
    } else if (entry.isFile()) {
      await onFile(from, to, childRel);
    }
    // sockets, fifos: skipped
  }
}

async function backup() {
  const staging = fs.mkdtempSync(path.join(os.tmpdir(), 'amadeus-bk-'));
  const files = [];
  const databases = [];
  try {
    for (const [name, root] of Object.entries(ROOTS)) {
      if (!fs.existsSync(root)) fail(`${root} yok; volume bağlı mı?`);
      await copyTree(root, path.join(staging, name), name, async (from, to, rel) => {
        if (/\.db-(wal|shm|journal)$/.test(rel)) return; // folded into the snapshot
        if (isSqlite(from)) {
          const src = new Database(from, { fileMustExist: true });
          try {
            await src.backup(to);
          } finally {
            src.close();
          }
          fs.chmodSync(to, fs.statSync(from).mode & 0o777);
          const info = inspectDb(to);
          if (!info.ok) fail(`${rel}: yedek kopyası bütünlük denetiminden geçmedi (${info.verdict})`);
          databases.push({ path: rel, tables: info.tables });
        } else {
          fs.copyFileSync(from, to);
        }
        files.push({ path: rel, size: fs.statSync(to).size, sha256: sha256(to) });
      });
    }
    const manifest = { format: 1, created_at: new Date().toISOString(), files, databases };
    fs.writeFileSync(path.join(staging, MANIFEST), `${JSON.stringify(manifest, null, 2)}\n`);
    const tar = spawnSync('tar', ['-c', '-C', staging, '-f', '-', '.'], { stdio: ['ignore', 'inherit', 'inherit'] });
    if (tar.status !== 0) fail('tar yazamadı');
    log(`yedek tamam: ${files.length} dosya, ${databases.length} SQLite veritabanı`);
  } finally {
    fs.rmSync(staging, { recursive: true, force: true });
  }
}

// Reads the archive on stdin into a staging directory and checks every file's
// size and hash and every database's integrity. Returns { staging, manifest }.
function stageAndVerify() {
  const staging = fs.mkdtempSync(path.join(os.tmpdir(), 'amadeus-vf-'));
  const tar = spawnSync('tar', ['-x', '-C', staging, '-f', '-'], { stdio: ['inherit', 'inherit', 'inherit'] });
  if (tar.status !== 0) fail('arşiv açılamadı (tar hatası)');
  let manifest;
  try {
    manifest = JSON.parse(fs.readFileSync(path.join(staging, MANIFEST), 'utf8'));
  } catch {
    fail(`${MANIFEST} okunamadı; bu bir Amadeus yedeği değil`);
  }
  if (manifest.format !== 1) fail(`desteklenmeyen yedek biçimi: ${manifest.format}`);
  for (const f of manifest.files) {
    const parts = f.path.split('/');
    if (!ROOTS[parts[0]] || parts.includes('..') || path.isAbsolute(f.path)) fail(`geçersiz yol: ${f.path}`);
    const abs = path.join(staging, f.path);
    if (!fs.existsSync(abs)) fail(`eksik dosya: ${f.path}`);
    if (fs.statSync(abs).size !== f.size || sha256(abs) !== f.sha256) fail(`bozuk dosya (özet uyuşmuyor): ${f.path}`);
  }
  for (const d of manifest.databases) {
    const info = inspectDb(path.join(staging, d.path));
    if (!info.ok) fail(`${d.path}: bütünlük denetimi başarısız (${info.verdict})`);
    if (JSON.stringify(info.tables) !== JSON.stringify(d.tables)) fail(`${d.path}: tablo satır sayıları manifestle uyuşmuyor`);
  }
  return { staging, manifest };
}

function summarize(manifest) {
  log(`yedek zamanı: ${manifest.created_at}`);
  for (const d of manifest.databases) {
    const counts = Object.entries(d.tables)
      .map(([t, n]) => `${t}=${n}`)
      .join(' ');
    log(`  ${d.path}: bütünlük ok  ${counts}`);
  }
}

function verify() {
  const { staging, manifest } = stageAndVerify();
  try {
    summarize(manifest);
    log(`DOĞRULANDI: ${manifest.files.length} dosya özetleri tutuyor, ${manifest.databases.length} veritabanı sağlam`);
  } finally {
    fs.rmSync(staging, { recursive: true, force: true });
  }
}

// Empties a directory but keeps the directory itself (it may be a volume mount
// point) and the excluded subtrees.
function wipe(dir, rel) {
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const childRel = `${rel}/${entry.name}`;
    if (EXCLUDED.has(childRel)) continue;
    const child = path.join(dir, entry.name);
    if (entry.isDirectory()) {
      wipe(child, childRel);
      try {
        fs.rmdirSync(child);
      } catch (e) {
        if (e.code !== 'EBUSY' && e.code !== 'ENOTEMPTY') throw e; // a mount point, or an excluded subtree inside
      }
    } else {
      fs.rmSync(child, { force: true });
    }
  }
}

async function restore() {
  const { staging, manifest } = stageAndVerify();
  try {
    summarize(manifest);
    for (const [name, root] of Object.entries(ROOTS)) {
      if (!fs.existsSync(root)) fail(`${root} yok; volume bağlı mı?`);
      wipe(root, name);
      const from = path.join(staging, name);
      if (!fs.existsSync(from)) continue;
      await copyTree(from, root, name, async (src, dst) => {
        fs.copyFileSync(src, dst);
      });
    }
    // The restored databases are read back from their final place.
    for (const d of manifest.databases) {
      const target = path.join(ROOTS[d.path.split('/')[0]], d.path.split('/').slice(1).join('/'));
      const info = inspectDb(target);
      if (!info.ok) fail(`${d.path}: geri yüklenen veritabanı sağlam değil (${info.verdict})`);
    }
    log(`GERİ YÜKLENDİ: ${manifest.files.length} dosya, ${manifest.databases.length} veritabanı`);
  } finally {
    fs.rmSync(staging, { recursive: true, force: true });
  }
}

const mode = process.argv[2];
const modes = { backup, verify, restore };
if (!modes[mode]) fail('kullanım: amadeus-backup.js backup|verify|restore');
Promise.resolve(modes[mode]()).catch((e) => fail(e && e.message ? e.message : String(e)));
