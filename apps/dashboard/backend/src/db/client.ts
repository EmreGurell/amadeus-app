import Database from 'better-sqlite3';
import {
  drizzle,
  type BetterSQLite3Database,
} from 'drizzle-orm/better-sqlite3';
import { migrate } from 'drizzle-orm/better-sqlite3/migrator';
import { existsSync, mkdirSync } from 'node:fs';
import { join } from 'node:path';
import { defaultDataDir } from './data-dir';
import * as schema from './schema';

export type DrizzleDb = BetterSQLite3Database<typeof schema> & { $client: Database.Database };

// Same directory TokenStoreService uses for github-token.json - one place
// under the user's home for Amadeus dashboard local state.
//
// Overridable via AMADEUS_DASHBOARD_DB_PATH so tests (and anyone running
// multiple dashboard instances) don't write into the real home directory.
// ':memory:' is also accepted for fully ephemeral runs (unit tests).
export function resolveDbPath(): string {
  const override = process.env.AMADEUS_DASHBOARD_DB_PATH;
  if (override) return override;
  const dir = defaultDataDir();
  if (!existsSync(dir)) mkdirSync(dir, { recursive: true, mode: 0o700 });
  return join(dir, 'dashboard.db');
}

// Migrations folder lives at the backend package root (../../drizzle from
// this file, both under ts-jest's in-place src/ and under compiled dist/).
function migrationsFolder(): string {
  return join(__dirname, '../../drizzle');
}

export function createDb(dbPath: string = resolveDbPath()): DrizzleDb {
  const sqlite = new Database(dbPath);
  sqlite.pragma('journal_mode = WAL');
  // SQLite's lower() only folds ASCII; chat search needs the same Turkish
  // locale rule the snippet code uses in JS (ChatService.search).
  sqlite.function('tr_lower', { deterministic: true }, (value: unknown) =>
    typeof value === 'string' ? value.normalize('NFC').toLocaleLowerCase('tr-TR') : value,
  );
  const db = drizzle(sqlite, { schema });
  migrate(db, { migrationsFolder: migrationsFolder() });
  return db;
}
