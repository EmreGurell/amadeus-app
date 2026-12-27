import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H4.1c: agents.memory_isolated, NOT NULL DEFAULT false. Existing agents
// read as not isolated; nothing else of their row changes.
const TAG = '0056_agent_memory_isolated';

describe('0056 agent memory_isolated migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');

  it('is the next journal entry after 0055', () => {
    const journal = JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'));
    const entry = journal.entries.find((e: { tag: string }) => e.tag === TAG);
    expect(entry).toBeDefined();
    expect(entry.idx).toBe(56);
    expect(journal.entries[56].tag).toBe(TAG);
    const sql = readFileSync(join(migrations, `${TAG}.sql`), 'utf8');
    expect(sql).toContain('ALTER TABLE `agents` ADD `memory_isolated` integer DEFAULT false NOT NULL');
  });

  it('gives a fresh database the column, not null with a false default', () => {
    const db = new Database(':memory:');
    try {
      migrate(drizzle(db), { migrationsFolder: migrations });
      const column = (db.prepare('PRAGMA table_info(agents)').all() as Array<{ name: string; notnull: number; dflt_value: string | null }>).find(
        (c) => c.name === 'memory_isolated',
      );
      expect(column).toBeDefined();
      expect(column!.notnull).toBe(1);
      expect(column!.dflt_value).toBe('false');
      db.prepare(
        "INSERT INTO agents (id,name,persona,task,brand,created_at,updated_at) VALUES ('yeni','Yeni','p','t','claude',1,1)",
      ).run();
      expect(db.prepare("SELECT memory_isolated FROM agents WHERE id = 'yeni'").get()).toEqual({ memory_isolated: 0 });
    } finally {
      db.close();
    }
  });

  it('keeps every existing agent on a database copy, not isolated and otherwise unchanged', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-memory-isolated-migration-'));
    const prior = join(temp, 'prior');
    mkdirSync(join(prior, 'meta'), { recursive: true });
    const journal = JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8'));
    journal.entries = journal.entries.filter((entry: { idx: number }) => entry.idx < 56);
    for (const entry of journal.entries) copyFileSync(join(migrations, `${entry.tag}.sql`), join(prior, `${entry.tag}.sql`));
    writeFileSync(join(prior, 'meta/_journal.json'), JSON.stringify(journal));
    const originalPath = join(temp, 'original.sqlite');
    const original = new Database(originalPath);
    let copy: Database.Database | undefined;
    try {
      migrate(drizzle(original), { migrationsFolder: prior });
      const insert = original.prepare(
        'INSERT INTO agents (id,name,persona,task,brand,memory_read_scopes,memory_write_policy,disabled,created_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?)',
      );
      insert.run('hera', 'Hera', 'p', 't', 'claude', '["kararlar"]', 'propose', 0, 1, 2);
      insert.run('zeus', 'Zeus', 'p', 't', 'codex', null, 'none', 1, 3, 4);
      insert.run('kirke', 'Kirke', 'p', 't', 'openai-compat', null, null, 0, 5, 6);
      const before = original.prepare('SELECT * FROM agents ORDER BY id').all() as Record<string, unknown>[];
      original.close();

      const copyPath = join(temp, 'copy.sqlite');
      copyFileSync(originalPath, copyPath);
      copy = new Database(copyPath);
      migrate(drizzle(copy), { migrationsFolder: migrations });

      expect(copy.prepare('SELECT * FROM agents ORDER BY id').all()).toEqual(
        before.map((row) => ({ ...row, memory_isolated: 0 })),
      );
      expect(copy.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      if (original.open) original.close();
      copy?.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
