import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

describe('0046 approval mode migration', () => {
  it('preserves all existing agent data on a database copy and defaults old and new rows to ask', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-approval-migration-'));
    const migrations = resolve(__dirname, '../../drizzle');
    const prior = join(temp, 'prior');
    mkdirSync(join(prior, 'meta'), { recursive: true });
    const journal = JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'));
    journal.entries = journal.entries.filter((entry: { idx: number }) => entry.idx < 46);
    for (const entry of journal.entries) copyFileSync(join(migrations, `${entry.tag}.sql`), join(prior, `${entry.tag}.sql`));
    writeFileSync(join(prior, 'meta/_journal.json'), JSON.stringify(journal));
    const originalPath = join(temp, 'original.sqlite');
    const original = new Database(originalPath);
    let copy: Database.Database | undefined;
    try {
      migrate(drizzle(original), { migrationsFolder: prior });
      original.prepare('INSERT INTO agents (id,name,persona,task,brand,extra_args,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?)')
        .run('coder', 'Coder', 'original persona', 'original task', 'claude', '["--trace"]', 1, 2);
      const before = original.prepare('SELECT * FROM agents').get() as Record<string, unknown>;
      original.close();
      const copyPath = join(temp, 'copy.sqlite');
      copyFileSync(originalPath, copyPath);
      copy = new Database(copyPath);
      migrate(drizzle(copy), { migrationsFolder: migrations });
      // memory_isolated: added by 0056 (H4.1c), which the full migration
      // folder runs too; an existing agent gets its false default.
      expect(copy.prepare('SELECT * FROM agents').get()).toEqual({ ...before, approval_mode: 'ask', memory_isolated: 0 });
      copy.prepare('INSERT INTO agents (id,name,persona,task,brand,created_at,updated_at) VALUES (?,?,?,?,?,?,?)')
        .run('new', 'New', 'p', 't', 'codex', 3, 3);
      expect(copy.prepare('SELECT approval_mode FROM agents WHERE id = ?').get('new')).toEqual({ approval_mode: 'ask' });
      expect(copy.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      if (original.open) original.close();
      copy?.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
