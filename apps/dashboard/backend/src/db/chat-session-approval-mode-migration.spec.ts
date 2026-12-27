import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

describe('0047 chat session approval mode migration', () => {
  it('preserves all existing session data on a database copy and leaves old overrides null', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-approval-migration-'));
    const migrations = resolve(__dirname, '../../drizzle');
    const prior = join(temp, 'prior');
    mkdirSync(join(prior, 'meta'), { recursive: true });
    const journal = JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'));
    journal.entries = journal.entries.filter((entry: { idx: number }) => entry.idx < 47);
    for (const entry of journal.entries) copyFileSync(join(migrations, `${entry.tag}.sql`), join(prior, `${entry.tag}.sql`));
    writeFileSync(join(prior, 'meta/_journal.json'), JSON.stringify(journal));
    const originalPath = join(temp, 'original.sqlite');
    const original = new Database(originalPath);
    let copy: Database.Database | undefined;
    try {
      migrate(drizzle(original), { migrationsFolder: prior });
      original.prepare('INSERT INTO chat_sessions (brand,cli_session_id,title,created_at,effort,fast) VALUES (?,?,?,?,?,?)')
        .run('claude', 'legacy-chat', 'Original title', 1, 'high', 1);
      const before = original.prepare('SELECT * FROM chat_sessions').get() as Record<string, unknown>;
      original.close();
      const copyPath = join(temp, 'copy.sqlite');
      copyFileSync(originalPath, copyPath);
      copy = new Database(copyPath);
      migrate(drizzle(copy), { migrationsFolder: migrations });
      // Later migrations add their own columns (0060 backfills last_activity_at from created_at).
      expect(copy.prepare('SELECT * FROM chat_sessions').get()).toEqual({ ...before, approval_mode: null, last_activity_at: before.created_at, archived_at: null });
      copy.prepare('UPDATE chat_sessions SET approval_mode = ? WHERE id = ?').run('full_auto', before.id);
      expect(copy.prepare('SELECT approval_mode FROM chat_sessions').get()).toEqual({ approval_mode: 'full_auto' });
      expect(copy.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      if (original.open) original.close();
      copy?.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
