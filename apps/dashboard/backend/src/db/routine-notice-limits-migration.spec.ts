import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H7.3e-3a: routine_notice_log and tasks.runner_identity (nullable).
const TAG = '0057_routine_notice_limits';

interface Journal {
  entries: Array<{ idx: number; tag: string }>;
}

describe('0057 routine notice limits migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;
  const columns = (db: Database.Database, table: string) =>
    (db.prepare(`PRAGMA table_info(${table})`).all() as Array<{ name: string; notnull: number }>).map((c) => [c.name, c.notnull]);

  it('gives a fresh database the table and the column', () => {
    expect(journal().entries.find((entry) => entry.tag === TAG)?.idx).toBe(57);
    const db = new Database(':memory:');
    try {
      migrate(drizzle(db), { migrationsFolder: migrations });
      expect(columns(db, 'routine_notice_log')).toEqual([['id', 1], ['rule_id', 1], ['at', 1]]);
      expect(columns(db, 'tasks')).toContainEqual(['runner_identity', 0]);
    } finally {
      db.close();
    }
  });

  it('keeps every task and run of a database at 0056, with no identity on tasks already claimed', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-notice-limits-migration-'));
    // The migrations up to one of them, so later ones do not change this test.
    const upTo = (last: number) => {
      const folder = join(temp, `up-to-${last}`);
      mkdirSync(join(folder, 'meta'), { recursive: true });
      const entries = journal().entries.filter((entry) => entry.idx <= last);
      for (const { tag } of entries) copyFileSync(join(migrations, `${tag}.sql`), join(folder, `${tag}.sql`));
      writeFileSync(join(folder, 'meta/_journal.json'), JSON.stringify({ ...journal(), entries }));
      return folder;
    };
    const db = new Database(join(temp, 'existing.sqlite'));
    try {
      migrate(drizzle(db), { migrationsFolder: upTo(56) });
      expect(columns(db, 'routine_notice_log')).toEqual([]);
      const task = db.prepare('INSERT INTO tasks (prompt,status,session_id,runner_id,runner_label,created_at,updated_at) VALUES (?,?,?,?,?,?,?)');
      task.run('bekleyen', 'pending', 's1', null, null, 1, 2);
      task.run('çalışan', 'running', 's2', 'runner-1', 'PC', 3, 4);
      db.prepare("INSERT INTO rule_runs (rule_id,fired_at,origin,task_id,outcome,detail) VALUES (7,3,'schedule',2,'created','{}')").run();
      const all = () => ({
        tasks: db.prepare('SELECT * FROM tasks ORDER BY id').all() as Record<string, unknown>[],
        runs: db.prepare('SELECT * FROM rule_runs ORDER BY id').all(),
      });
      const before = all();

      migrate(drizzle(db), { migrationsFolder: upTo(57) });

      expect(all()).toEqual({ ...before, tasks: before.tasks.map((row) => ({ ...row, runner_identity: null })) });
      expect(db.prepare('SELECT count(*) AS n FROM routine_notice_log').get()).toEqual({ n: 0 });
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
