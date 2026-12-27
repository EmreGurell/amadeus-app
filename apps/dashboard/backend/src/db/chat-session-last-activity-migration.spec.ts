import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';

// H7.2f: chat_sessions.last_activity_at (nullable, backfilled once).
const TAG = '0060_chat_last_activity';

interface Journal {
  entries: Array<{ idx: number; tag: string }>;
}

describe('0060 chat last_activity_at migration', () => {
  const migrations = resolve(__dirname, '../../drizzle');
  const journal = () => JSON.parse(readFileSync(join(migrations, 'meta/_journal.json'), 'utf8')) as Journal;

  it('gives a fresh database one nullable column', () => {
    expect(journal().entries.find((entry) => entry.tag === TAG)?.idx).toBe(60);
    const db = new Database(':memory:');
    try {
      migrate(drizzle(db), { migrationsFolder: migrations });
      const cols = db.prepare('PRAGMA table_info(chat_sessions)').all() as Array<{ name: string; notnull: number }>;
      expect(cols.find((c) => c.name === 'last_activity_at')?.notnull).toBe(0);
    } finally {
      db.close();
    }
  });

  it('backfills chats with and without messages from created_at, and a second open changes nothing', () => {
    const temp = mkdtempSync(join(tmpdir(), 'amadeus-last-activity-migration-'));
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
      migrate(drizzle(db), { migrationsFolder: upTo(59) });
      const insert = db.prepare('INSERT INTO chat_sessions (brand,cli_session_id,title,created_at) VALUES (?,?,?,?)');
      insert.run('claude', 'with-messages', 'Mesajlı', 100);
      insert.run('claude', 'without-messages', 'Mesajsız', 200);
      db.prepare("INSERT INTO chat_messages (chat_session_id,seq,kind,text) VALUES (1,0,'user','merhaba')").run();
      const before = db.prepare('SELECT * FROM chat_sessions ORDER BY id').all() as Record<string, unknown>[];

      migrate(drizzle(db), { migrationsFolder: upTo(60) });
      const after = db.prepare('SELECT * FROM chat_sessions ORDER BY id').all();
      // chat_messages has no time column, so created_at is the one honest source for both.
      expect(after).toEqual(before.map((row) => ({ ...row, last_activity_at: row.created_at })));

      db.prepare('UPDATE chat_sessions SET last_activity_at = 999 WHERE id = 1').run();
      migrate(drizzle(db), { migrationsFolder: upTo(60) });
      expect((db.prepare('SELECT last_activity_at FROM chat_sessions WHERE id = 1').get() as { last_activity_at: number }).last_activity_at).toBe(999);
      expect(db.pragma('integrity_check', { simple: true })).toBe('ok');
    } finally {
      db.close();
      rmSync(temp, { recursive: true, force: true });
    }
  });
});
