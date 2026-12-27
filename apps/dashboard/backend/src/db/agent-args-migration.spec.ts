import Database from 'better-sqlite3';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';

describe('0038 Codex agent args migration', () => {
  it('removes legacy permission pairs, preserves explicit access and Claude rows, and is idempotent', () => {
    const sqlite = new Database(':memory:');
    sqlite.exec(`
      CREATE TABLE agents (
        id TEXT PRIMARY KEY NOT NULL,
        brand TEXT NOT NULL,
        extra_args TEXT,
        filesystem_access TEXT
      );
      INSERT INTO agents VALUES
        ('codex-auto', 'codex', '["--model","gpt","--permission-mode","acceptEdits","--trace","--permission-mode","default"]', NULL),
        ('codex-empty', 'codex', '["--permission-mode","acceptEdits"]', ''),
        ('codex-explicit', 'codex', '["--permission-mode","default","--flag"]', 'workspace_rw'),
        ('codex-malformed', 'codex', 'invalid-json', NULL),
        ('codex-other-mode', 'codex', '["--permission-mode","auto","--flag"]', NULL),
        ('claude', 'claude', '["--permission-mode","acceptEdits"]', NULL);
    `);

    const migration = readFileSync(
      resolve(__dirname, '../../drizzle/0038_codex_agent_permission_args.sql'),
      'utf8',
    );
    sqlite.exec(migration);

    const readAgent = (id: string) =>
      sqlite.prepare('SELECT extra_args, filesystem_access FROM agents WHERE id = ?').get(id) as {
        extra_args: string | null;
        filesystem_access: string | null;
      };

    expect(readAgent('codex-auto')).toEqual({
      extra_args: '["--model","gpt","--trace"]',
      filesystem_access: 'workspace_rw',
    });
    expect(readAgent('codex-empty')).toEqual({
      extra_args: null,
      filesystem_access: 'workspace_rw',
    });
    expect(readAgent('codex-explicit')).toEqual({
      extra_args: '["--flag"]',
      filesystem_access: 'workspace_rw',
    });
    expect(readAgent('codex-other-mode')).toEqual({
      extra_args: '["--permission-mode","auto","--flag"]',
      filesystem_access: null,
    });
    expect(readAgent('codex-malformed')).toEqual({
      extra_args: 'invalid-json',
      filesystem_access: null,
    });
    expect(readAgent('claude')).toEqual({
      extra_args: '["--permission-mode","acceptEdits"]',
      filesystem_access: null,
    });

    const afterFirstRun = sqlite.prepare('SELECT * FROM agents ORDER BY id').all();
    sqlite.exec(migration);
    expect(sqlite.prepare('SELECT * FROM agents ORDER BY id').all()).toEqual(afterFirstRun);
    sqlite.close();
  });
});
