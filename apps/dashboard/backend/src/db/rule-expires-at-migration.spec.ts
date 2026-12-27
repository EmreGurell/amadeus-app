import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H7.2b: rules.expires_at (nullable).
const TAG = '0059_rule_expires_at';

interface Journal {
  entries: Array<{ idx: number; tag: string }>;
}

describe('0059 rule expires_at migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;

  it('gives a fresh database one nullable column', () => {
    expect(journal().entries.find((entry) => entry.tag === TAG)?.idx).toBe(59);
    const db = new Database(':memory:');
    try {
      migrate(drizzle(db), { migrationsFolder: migrations });
      const cols = db.prepare('PRAGMA table_info(rules)').all() as Array<{ name: string; notnull: number }>;
      expect(cols.find((c) => c.name === 'expires_at')?.notnull).toBe(0);
    } finally {
      db.close();
    }
  });

  it('applies to a database at 0058 with rules in it and leaves them as they were', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-rule-expires-at-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(58) });
      db.prepare(
        "INSERT INTO rules (name,enabled,trigger_kind,trigger_config,prompt,mode,runner,pre_approved,sources,delivery_targets,timezone,created_at,updated_at,revision,created_via,created_session_id) VALUES ('eski',1,'schedule','{\"type\":\"interval\",\"every_minutes\":5}','x','single','desktop','[]','[]','[]','Europe/Istanbul',1,2,0,'agent','s1')",
      ).run();
      const before = db.prepare('SELECT * FROM rules ORDER BY id').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(59) });

      expect(db.prepare('SELECT * FROM rules ORDER BY id').all()).toEqual(
        before.map((row) => ({ ...row, expires_at: null })),
      );
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
