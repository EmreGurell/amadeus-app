import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H8.2-1: the plugins table and skills.plugin_id (nullable).
const TAG = '0061_plugins';

interface Journal {
  entries: Array<{ idx: number; tag: string }>;
}

describe('0063 plugin lists migration (H8.2-5a)', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;

  it('upgrades a database at 0062: old plugin rows are the same plus two empty columns', () => {
    expect(journal().entries.find((entry) => entry.tag === '0063_plugin_marketplaces')?.idx).toBe(63);
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-plugin-lists-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(62) });
      db.prepare(
        "INSERT INTO plugins (id,name,description,source_url,source_ref,content_digest,inventory,trust,created_at) VALUES ('p-1','p','d','https://e.com/p.git','v1','x','{}','talimat',1)",
      ).run();
      db.prepare(
        "INSERT INTO skills (id,name,description,type,source,tags,content,plugin_id,created_at,updated_at) VALUES ('a-1','a','d','prompt','authored','[]','x','p-1',1,2)",
      ).run();
      const plugin = db.prepare('SELECT * FROM plugins').all() as Record<string, unknown>[];
      const skill = db.prepare('SELECT * FROM skills').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(63) });

      expect(db.prepare('SELECT * FROM plugins').all()).toEqual(
        plugin.map((row) => ({ ...row, marketplace_plugin: null, selection: null })),
      );
      expect(db.prepare('SELECT * FROM skills').all()).toEqual(skill);
      expect(db.prepare('SELECT count(*) AS n FROM plugin_marketplaces').get()).toEqual({ n: 0 });
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});

describe('0062 plugin update migration (H8.2-3)', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;

  it('upgrades a database at 0061 and leaves its plugin and skill rows as they were', () => {
    expect(journal().entries.find((entry) => entry.tag === '0062_plugin_update')?.idx).toBe(62);
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-plugin-update-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(61) });
      db.prepare(
        "INSERT INTO plugins (id,name,description,source_url,content_digest,inventory,trust,created_at) VALUES ('p-1','p','d','https://e.com/p.git','x','{}','talimat',1)",
      ).run();
      db.prepare(
        "INSERT INTO skills (id,name,description,type,source,tags,content,plugin_id,created_at,updated_at) VALUES ('a-1','a','d','prompt','authored','[]','x','p-1',1,2)",
      ).run();
      const plugin = db.prepare('SELECT * FROM plugins').all() as Record<string, unknown>[];
      const skill = db.prepare('SELECT * FROM skills').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(62) });

      expect(db.prepare('SELECT * FROM plugins').all()).toEqual(plugin.map((row) => ({ ...row, source_ref: null })));
      expect(db.prepare('SELECT * FROM skills').all()).toEqual(skill.map((row) => ({ ...row, needs_reapproval: 0 })));
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});

describe('0061 plugins migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;

  it('applies to a database at 0060 and leaves its skills as they were', () => {
    expect(journal().entries.find((entry) => entry.tag === TAG)?.idx).toBe(61);
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-plugins-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(60) });
      db.prepare(
        "INSERT INTO skills (id,name,description,type,source,tags,content,created_at,updated_at) VALUES ('a-1','a','d','prompt','authored','[]','x',1,2)",
      ).run();
      const before = db.prepare('SELECT * FROM skills').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(61) });

      expect(db.prepare('SELECT * FROM skills').all()).toEqual(before.map((row) => ({ ...row, plugin_id: null })));
      expect(db.prepare('SELECT count(*) AS n FROM plugins').get()).toEqual({ n: 0 });
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
