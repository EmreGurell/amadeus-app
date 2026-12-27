import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H7.2a: rules.created_via / created_session_id / created_agent_id (nullable).
const TAG = '0058_rule_created_via';

interface Journal {
  entries: Array<{ idx: number; tag: string }>;
}

describe('0058 rule created_via migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;
  const columns = (db: Database.Database, table: string) =>
    (db.prepare(`PRAGMA table_info(${table})`).all() as Array<{ name: string; notnull: number }>).map((c) => [c.name, c.notnull]);

  it('gives a fresh database three nullable columns', () => {
    expect(journal().entries.find((entry) => entry.tag === TAG)?.idx).toBe(58);
    const db = new Database(':memory:');
    try {
      migrate(drizzle(db), { migrationsFolder: migrations });
      const rules = columns(db, 'rules');
      expect(rules).toContainEqual(['created_via', 0]);
      expect(rules).toContainEqual(['created_session_id', 0]);
      expect(rules).toContainEqual(['created_agent_id', 0]);
    } finally {
      db.close();
    }
  });

  it('keeps the rules of a database at 0057 untouched, with no source on them', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-rule-created-via-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(57) });
      db.prepare(
        "INSERT INTO rules (name,enabled,trigger_kind,trigger_config,prompt,mode,runner,pre_approved,sources,delivery_targets,timezone,created_at,updated_at,revision) VALUES ('eski',1,'schedule','{\"type\":\"interval\",\"every_minutes\":5}','x','single','desktop','[]','[]','[]','Europe/Istanbul',1,2,0)",
      ).run();
      const before = db.prepare('SELECT * FROM rules ORDER BY id').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(58) });

      const after = db.prepare('SELECT * FROM rules ORDER BY id').all();
      expect(after).toEqual(
        before.map((row) => ({ ...row, created_via: null, created_session_id: null, created_agent_id: null })),
      );
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
