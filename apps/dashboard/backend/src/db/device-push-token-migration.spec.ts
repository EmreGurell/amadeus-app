import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

describe('0055 device push token migration', () => {
  it('only adds nullable columns: existing devices survive on a database copy, unchanged and without a token', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-push-token-migration-'));
    const migrations = resolve(__dirname, '../../drizzle');
    const prior = join(temp, 'prior');
    mkdirSync(join(prior, 'meta'), { recursive: true });
    const journal = JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'));
    expect(journal.entries.some((entry: { tag: string }) => entry.tag === '0055_device_push_token')).toBe(true);
    journal.entries = journal.entries.filter((entry: { idx: number }) => entry.idx < 55);
    for (const entry of journal.entries) copyFileSync(join(migrations, `${entry.tag}.sql`), join(prior, `${entry.tag}.sql`));
    writeFileSync(join(prior, 'meta/_journal.json'), JSON.stringify(journal));
    const originalPath = join(temp, 'original.sqlite');
    const original = new Database(originalPath);
    let copy: Database.Database | undefined;
    try {
      migrate(drizzle(original), { migrationsFolder: prior });
      const insert = original.prepare(
        'INSERT INTO devices (id,name,platform,token_hash,created_at,last_seen_at,revoked_at) VALUES (?,?,?,?,?,?,?)',
      );
      insert.run('aaaaaaaaaaaaaaaa', 'Telefon', 'ios', 'a'.repeat(64), 1, 2, null);
      insert.run('bbbbbbbbbbbbbbbb', 'Eski', 'android', 'b'.repeat(64), 3, null, 4);
      insert.run('cccccccccccccccc', 'Masaüstü', 'desktop', 'c'.repeat(64), 5, 6, null);
      const before = original.prepare('SELECT * FROM devices ORDER BY id').all() as Record<string, unknown>[];
      original.close();

      const copyPath = join(temp, 'copy.sqlite');
      copyFileSync(originalPath, copyPath);
      copy = new Database(copyPath);
      migrate(drizzle(copy), { migrationsFolder: migrations });

      const empty = { push_token: null, push_provider: null, push_environment: null, push_updated_at: null };
      expect(copy.prepare('SELECT * FROM devices ORDER BY id').all()).toEqual(before.map((row) => ({ ...row, ...empty })));

      // No unique index: a re-paired phone may bring the same token to a
      // second row (the sender dedupes instead).
      const indexes = copy.prepare("SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'devices'").all() as Array<{ name: string }>;
      expect(indexes.map((index) => index.name)).not.toContain('devices_push_token_unique');
      const setToken = copy.prepare('UPDATE devices SET push_token = ? WHERE id = ?');
      setToken.run('ab'.repeat(32), 'aaaaaaaaaaaaaaaa');
      setToken.run('ab'.repeat(32), 'cccccccccccccccc');
      expect(copy.prepare('SELECT count(*) AS n FROM devices WHERE push_token = ?').get('ab'.repeat(32))).toEqual({ n: 2 });
      expect(copy.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      if (original.open) original.close();
      copy?.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
