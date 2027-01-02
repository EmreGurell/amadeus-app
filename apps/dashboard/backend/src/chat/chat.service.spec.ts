import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import Database from 'better-sqlite3';
import { eq, sql, type SQLWrapper } from 'drizzle-orm';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { join, resolve } from 'node:path';
import { tmpdir } from 'node:os';
import { agents, chatAttachmentReleaseQueue, chatMessages, chatSessions, projects } from '../db/schema';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { ProjectSourcesService } from '../project-sources/project-sources.service';
import { ATTACHMENT_RELEASE_BATCH_SIZE, ATTACHMENT_RELEASE_DELAY_MS, ChatService, type ChatMessageAttachment, type ChatMessageItem } from './chat.service';

function createLegacyProjectsChatSchema(): Database.Database {
  const sqlite = new Database(':memory:');
  sqlite.exec(`
    CREATE TABLE projects (
      id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
      name TEXT NOT NULL,
      repo_path TEXT NOT NULL,
      vault_note TEXT NOT NULL,
      github_url TEXT,
      default_branch TEXT
    );
    CREATE TABLE chat_projects (
      id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
      name TEXT NOT NULL,
      icon TEXT NOT NULL,
      color TEXT NOT NULL,
      instructions TEXT DEFAULT '' NOT NULL,
      created_at INTEGER NOT NULL,
      updated_at INTEGER NOT NULL
    );
    CREATE TABLE chat_sessions (
      id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
      agent_id TEXT,
      brand TEXT NOT NULL,
      project_id INTEGER,
      chat_project_id INTEGER,
      adhoc_workdir TEXT,
      cli_session_id TEXT NOT NULL,
      title TEXT NOT NULL,
      created_at INTEGER NOT NULL
    );
  `);
  return sqlite;
}

describe('ChatService', () => {
  let db: DrizzleDb;
  let service: ChatService;
  let events: EventsService;

  beforeEach(() => {
    db = createDb(':memory:'); // fresh, unseeded schema per test
    events = new EventsService(db);
    service = new ChatService(db, events);
  });

  it('keeps routine result sessions read-only and reserves their identifier', () => {
    expect(() => service.create({ brand: 'claude', title: 'Fake', cli_session_id: 'routine-result:1' })).toThrow(BadRequestException);
    const row = db.insert(chatSessions).values({ brand: 'claude', title: 'Result', cli_session_id: 'routine-result:1', created_at: new Date() }).returning().get();
    expect(() => service.replaceMessages(row.id, [{ kind: 'text', text: 'tampered' }])).toThrow(ConflictException);
    expect(() => service.patchMessages(row.id, { from_seq: 0, items: [{ kind: 'text', text: 'tampered' }], expected_count: 0, expected_last_id: null })).toThrow(ConflictException);
    expect(() => service.updateSession(row.id, { approval_mode: 'ask' })).toThrow(ConflictException);
    service.remove(row.id);
  });

  it('tells whether a chat row exists, for the gateway proxy', () => {
    const row = service.create({
      brand: 'claude',
      cli_session_id: 'exists',
      title: 'Exists',
    });
    expect(service.chatSessionExists(row.id)).toBe(true);
    expect(service.chatSessionExists(row.id + 1)).toBe(false);
    service.remove(row.id);
    expect(service.chatSessionExists(row.id)).toBe(false);
  });

  describe('archive', () => {
    it('puts a chat away, keeps the first time, and takes it back', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'arch', title: 'Arch' });
      expect(row.archived_at).toBeNull();
      const away = service.updateSession(row.id, { archived: true }).archived_at;
      expect(away).toBeInstanceOf(Date);
      expect(service.updateSession(row.id, { archived: true }).archived_at).toEqual(away);
      expect(service.list().find((item) => item.id === row.id)?.archived_at).toEqual(away);
      expect(service.updateSession(row.id, { archived: false }).archived_at).toBeNull();
    });
    it('comes back with a new message, and takes only a yes or a no', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'arch-back', title: 'Arch' });
      service.updateSession(row.id, { archived: true });
      service.replaceMessages(row.id, [{ kind: 'user', text: 'yeniden' }]);
      expect(service.list().find((item) => item.id === row.id)?.archived_at).toBeNull();
      expect(() => service.updateSession(row.id, { archived: 'evet' })).toThrow(BadRequestException);
    });
  });

  describe('rename', () => {
    it('takes a new name, trimmed and no longer than a title, and leaves the rest alone', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'name', title: 'Eski' });
      expect(service.updateSession(row.id, { title: '  Yeni ad ' })).toEqual({ ...row, title: 'Yeni ad' });
      expect(service.updateSession(row.id, { title: 'x'.repeat(80) }).title).toHaveLength(60);
      expect(() => service.updateSession(row.id, { title: '  ' })).toThrow(BadRequestException);
      expect(() => service.updateSession(row.id, { title: 5 })).toThrow(BadRequestException);
    });
  });

  describe('session account (H8.5b: a chat moved to another account)', () => {
    it('follows the account of a brand chat and leaves the rest of the row alone', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'acct', title: 'Acct', account_id: 'claude-1', model: 'sonnet' });
      const moved = service.updateSession(row.id, { account_id: 'claude-2' });
      expect(moved).toMatchObject({ account_id: 'claude-2', brand: 'claude', model: 'sonnet', cli_session_id: 'acct' });
      expect(service.list().find((item) => item.id === row.id)?.account_id).toBe('claude-2');
      // The same value again is no change.
      expect(service.updateSession(row.id, { account_id: 'claude-2' }).account_id).toBe('claude-2');
      // Together with another setting.
      expect(service.updateSession(row.id, { account_id: 'claude-3', approval_mode: 'ask' })).toMatchObject({ account_id: 'claude-3', approval_mode: 'ask' });
      expect(service.updateSession(row.id, { account_id: null }).account_id).toBeNull();
    });
    it('validates as create does', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'acct-bad', title: 'Bad', account_id: 'claude-1' });
      for (const value of ['', '   ', 42, true, {}]) {
        expect(() => service.updateSession(row.id, { account_id: value })).toThrow(BadRequestException);
      }
      expect(service.list().find((item) => item.id === row.id)?.account_id).toBe('claude-1');
    });
    it('refuses an agent chat and a routine result', () => {
      const agentRow = db.insert(chatSessions).values({ brand: 'claude', agent_id: 'hera', title: 'Agent', cli_session_id: 'acct-agent', created_at: new Date() }).returning().get();
      expect(() => service.updateSession(agentRow.id, { account_id: 'claude-2' })).toThrow(BadRequestException);
      expect(service.list().find((item) => item.id === agentRow.id)?.account_id).toBeNull();
      const routine = db.insert(chatSessions).values({ brand: 'claude', title: 'Result', cli_session_id: 'routine-result:2', created_at: new Date() }).returning().get();
      expect(() => service.updateSession(routine.id, { account_id: 'claude-2' })).toThrow(ConflictException);
      expect(() => service.updateSession(999999, { account_id: 'claude-2' })).toThrow();
    });
  });

  describe('session approval mode', () => {
    it('creates, reads, patches and clears the override without changing the target', () => {
      const row = service.create({ brand: 'claude', cli_session_id: 'approval', title: 'Approval', approval_mode: 'full_auto' });
      expect(row.approval_mode).toBe('full_auto');
      expect(service.list()[0].approval_mode).toBe('full_auto');
      expect(service.updateSession(row.id, { approval_mode: 'ask' })).toMatchObject({ approval_mode: 'ask', brand: 'claude' });
      expect(service.updateSession(row.id, { approval_mode: '' }).approval_mode).toBeNull();
      expect(service.updateSession(row.id, { approval_mode: null }).approval_mode).toBeNull();
    });
    it('rejects invalid modes on create and patch', () => {
      const row = service.create({ brand: 'codex', cli_session_id: 'valid', title: 'Valid' });
      expect(row.approval_mode).toBeNull();
      for (const value of ['invalid', 42, true, {}]) {
        expect(() => service.create({ brand: 'codex', cli_session_id: 'bad', title: 'Bad', approval_mode: value as string })).toThrow(BadRequestException);
        expect(() => service.updateSession(row.id, { approval_mode: value })).toThrow(BadRequestException);
      }
      expect(service.list()).toHaveLength(1);
    });
    it('migration 0047 keeps a legacy session and defaults its override to null', () => {
      const sqlite = new Database(':memory:');
      try {
        sqlite.exec("CREATE TABLE chat_sessions (id INTEGER PRIMARY KEY, title TEXT); INSERT INTO chat_sessions VALUES (1, 'Legacy');");
        sqlite.exec(readFileSync(resolve(__dirname, '../../drizzle/0047_chat_session_approval_mode.sql'), 'utf8'));
        expect(sqlite.prepare('SELECT * FROM chat_sessions').get()).toEqual({ id: 1, title: 'Legacy', approval_mode: null });
      } finally { sqlite.close(); }
    });
  });

  it('list() returns an empty array on a fresh database', () => {
    expect(service.list()).toEqual([]);
  });

  describe('search()', () => {
    it('matches titles before messages and returns the title as the snippet', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'search-title', title: 'needle in title' });
      service.replaceMessages(session.id, [{ kind: 'user', text: 'needle in message' }]);

      expect(service.search(' needle ')[0].match).toMatchObject({
        kind: 'title',
        seq: null,
        role: null,
        snippet: 'needle in title',
        match_start: 0,
        match_length: 6,
      });
    });

    it('returns the newest matching user/text message with snippet offsets', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'search-message', title: 'unrelated' });
      service.replaceMessages(session.id, [
        { kind: 'user', text: 'older needle' },
        { kind: 'text', text: `${'prefix '.repeat(20)}needle${' suffix'.repeat(20)}\ncontinued` },
      ]);

      const match = service.search('needle')[0].match;
      expect(match.kind).toBe('message');
      expect(match.seq).toBe(1);
      expect(match.role).toBe('assistant');
      expect(match.match_length).toBe(6);
      expect(match.snippet).not.toContain('\n');
      expect(match.snippet.slice(match.match_start, match.match_start + match.match_length).toLocaleLowerCase('tr-TR'))
        .toBe('needle');

      const userSession = service.create({
        brand: 'claude', cli_session_id: 'search-user-role', title: 'unrelated',
      });
      service.replaceMessages(userSession.id, [{ kind: 'user', text: 'needle from user' }]);
      const userMatch = service.search('needle').find((result) => result.id === userSession.id)?.match;
      expect(userMatch?.role).toBe('user');
    });

    it('maps snippet offsets back to the original text after a decomposed dotted I', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'search-offset-map', title: 'unrelated' });
      service.replaceMessages(session.id, [{ kind: 'user', text: 'I\u0307 needle' }]);

      const match = service.search('needle')[0].match;

      // The snippet is cut from the NFC text, where I + U+0307 is one character.
      expect(match.match_start).toBe(2);
      expect(match.match_length).toBe(6);
      expect(match.snippet.slice(match.match_start, match.match_start + match.match_length)).toBe('needle');
    });

    it('finds and highlights a decomposed dotted I the same way SQL does', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'search-decomposed-i', title: 'unrelated' });
      service.replaceMessages(session.id, [{ kind: 'user', text: 'prefix I\u0307stanbul' }]);

      const match = service.search('istanbul')[0].match;

      expect(match.snippet.slice(match.match_start, match.match_start + match.match_length)).toBe('\u0130stanbul');
    });

    it('plans search candidates without a correlated messages subquery', () => {
      const query = (service as unknown as {
        buildSearchCandidatesQuery: (searchQuery: string, limit: number) => SQLWrapper;
      }).buildSearchCandidatesQuery('needle', 10);
      const compiledQuery = (query as unknown as {
        toSQL: () => { sql: string; params: unknown[] };
      }).toSQL();
      const plan = db.$client.prepare(`EXPLAIN QUERY PLAN ${compiledQuery.sql}`)
        .all(...compiledQuery.params) as Array<{ detail: string }>;
      const planText = plan.map((row) => row.detail).join('\n');

      expect(planText).not.toMatch(/CORRELATED SCALAR SUBQUERY/i);
      expect(plan.map((row) => row.detail).filter((detail) => /SCAN chat_messages/i.test(detail))).toHaveLength(1);
    });

    it('does not search tool, thinking, or error messages', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'search-hidden', title: 'unrelated' });
      service.replaceMessages(session.id, [
        { kind: 'tool', text: 'needle' },
        { kind: 'thinking', text: 'needle' },
        { kind: 'error', text: 'needle' },
      ]);

      expect(service.search('needle')).toEqual([]);
    });

    it('filters by agent_id only when the parameter is given', () => {
      const hera = service.create({ brand: 'claude', cli_session_id: 'search-agent-hera', title: 'needle hera', agent_id: 'hera' });
      const zeus = service.create({ brand: 'codex', cli_session_id: 'search-agent-zeus', title: 'needle zeus', agent_id: 'zeus' });
      const claude = service.create({ brand: 'claude', cli_session_id: 'search-agent-none-claude', title: 'needle claude' });
      const codex = service.create({ brand: 'codex', cli_session_id: 'search-agent-none-codex', title: 'needle codex' });
      const ids = (rows: { id: number }[]) => rows.map((row) => row.id).sort((a, b) => a - b);

      // No parameter: every session, as the desktop and mobile search expect.
      expect(ids(service.search('needle'))).toEqual(ids([hera, zeus, claude, codex]));
      expect(ids(service.search('needle', undefined, 'hera'))).toEqual([hera.id]);
      expect(service.search('needle', undefined, 'athena')).toEqual([]);
      // A brand chat or an empty value is a chat with no agent (agent_id NULL).
      for (const agentId of ['brand:claude', 'brand:codex', '', '  ']) {
        expect(ids(service.search('needle', undefined, agentId))).toEqual(ids([claude, codex]));
      }
      expect(() => service.search('needle', undefined, ['hera', 'zeus'])).toThrow(BadRequestException);
    });

    it('applies the agent filter before the limit', () => {
      const own = service.create({ brand: 'claude', cli_session_id: 'search-limit-own', title: 'needle own', agent_id: 'hera' });
      for (let i = 0; i < 3; i += 1) {
        service.create({ brand: 'claude', cli_session_id: `search-limit-other-${i}`, title: 'needle other', agent_id: 'zeus' });
      }

      expect(service.search('needle', '1', 'hera').map((row) => row.id)).toEqual([own.id]);
    });

    // H4.1d: recall's scope all. Every chat whose agent has a record here that
    // is not memory-isolated, plus the chats with no agent; an isolated
    // agent's chats and a chat whose agent has no record (deleted) stay out.
    describe('scope all', () => {
      const ids = (rows: { id: number }[]) => rows.map((row) => row.id).sort((a, b) => a - b);
      const addAgent = (id: string, memoryIsolated = false) => {
        const now = new Date();
        db.insert(agents).values({
          id, name: id, persona: 'p', task: 't', brand: 'claude', memory_isolated: memoryIsolated, created_at: now, updated_at: now,
        }).run();
      };
      const seed = () => {
        addAgent('hera');
        addAgent('zeus');
        addAgent('iris', true);
        return {
          hera: service.create({ brand: 'claude', cli_session_id: 'all-hera', title: 'needle hera', agent_id: 'hera' }),
          zeus: service.create({ brand: 'codex', cli_session_id: 'all-zeus', title: 'needle zeus', agent_id: 'zeus' }),
          iris: service.create({ brand: 'claude', cli_session_id: 'all-iris', title: 'needle iris', agent_id: 'iris' }),
          gone: service.create({ brand: 'claude', cli_session_id: 'all-gone', title: 'needle gone', agent_id: 'gone' }),
          plain: service.create({ brand: 'claude', cli_session_id: 'all-plain', title: 'needle plain' }),
        };
      };

      it('returns every non-isolated agent and the agent-less chats, never an isolated or unknown agent', () => {
        const s = seed();
        expect(ids(service.search('needle', undefined, undefined, { scope: 'all' }))).toEqual(ids([s.hera, s.zeus, s.plain]));
      });

      it('reads isolation at search time', () => {
        const s = seed();
        db.update(agents).set({ memory_isolated: true }).where(eq(agents.id, 'hera')).run();
        db.update(agents).set({ memory_isolated: false }).where(eq(agents.id, 'iris')).run();
        expect(ids(service.search('needle', undefined, undefined, { scope: 'all' }))).toEqual(ids([s.zeus, s.iris, s.plain]));
      });

      it('leaves out the agents the caller names as well, before the limit', () => {
        const s = seed();
        expect(ids(service.search('needle', undefined, undefined, { scope: 'all', exclude_agent_ids: 'zeus, hera' }))).toEqual([s.plain.id]);
        for (let i = 0; i < 3; i += 1) {
          service.create({ brand: 'claude', cli_session_id: `all-busy-${i}`, title: 'needle busy', agent_id: 'iris' });
        }
        // The isolated agent's newer chats do not take the page.
        expect(service.search('needle', '1', undefined, { scope: 'all', exclude_agent_ids: 'zeus' }).map((row) => row.id)).toEqual([s.plain.id]);
      });

      it('leaves out the calling chat by its cli_session_id, in either scope', () => {
        const s = seed();
        expect(ids(service.search('needle', undefined, undefined, { scope: 'all', exclude_cli_session_id: 'all-hera' }))).toEqual(ids([s.zeus, s.plain]));
        expect(service.search('needle', undefined, 'hera', { exclude_cli_session_id: 'all-hera' })).toEqual([]);
        expect(ids(service.search('needle', undefined, 'hera', { exclude_cli_session_id: 'other' }))).toEqual([s.hera.id]);
      });

      it('refuses a malformed scope request', () => {
        seed();
        for (const options of [
          { scope: 'self' },
          { scope: ['all', 'all'] },
          { exclude_agent_ids: 'hera' },
          { scope: 'all', exclude_agent_ids: ['hera'] },
          { scope: 'all', exclude_cli_session_id: ['a', 'b'] },
        ]) {
          expect(() => service.search('needle', undefined, undefined, options)).toThrow(BadRequestException);
        }
        // agent_id names one agent; scope all is every agent: not both.
        expect(() => service.search('needle', undefined, 'hera', { scope: 'all' })).toThrow(BadRequestException);
      });

      it('leaves the desktop and mobile search, which sends no scope, as it was', () => {
        const s = seed();
        expect(ids(service.search('needle'))).toEqual(ids([s.hera, s.zeus, s.iris, s.gone, s.plain]));
        expect(ids(service.search('needle', undefined, undefined, {}))).toEqual(ids([s.hera, s.zeus, s.iris, s.gone, s.plain]));
        expect(ids(service.search('needle', undefined, 'iris'))).toEqual([s.iris.id]);
      });
    });

    it('treats percent and underscore as literal query characters', () => {
      const percent = service.create({ brand: 'claude', cli_session_id: 'search-percent', title: '100% ready' });
      service.create({ brand: 'claude', cli_session_id: 'search-percent-other', title: '100x ready' });
      const underscore = service.create({ brand: 'claude', cli_session_id: 'search-underscore', title: 'a_b' });
      service.create({ brand: 'claude', cli_session_id: 'search-underscore-other', title: 'axb' });

      expect(service.search('%').map((row) => row.id)).toEqual([percent.id]);
      expect(service.search('a_b').map((row) => row.id)).toEqual([underscore.id]);
    });

    it('matches Turkish dotted I case-insensitively', () => {
      const dotted = service.create({ brand: 'claude', cli_session_id: 'search-turkish-dotted', title: 'İstanbul planı' });
      const dotless = service.create({ brand: 'claude', cli_session_id: 'search-turkish-dotless', title: 'Istanbul alternative' });

      expect(service.search('istanbul').map((row) => row.id)).toEqual([dotted.id]);
      expect(service.search('ıstanbul').map((row) => row.id)).toEqual([dotless.id]);
    });

    it('folds non-ASCII uppercase letters outside Turkish the same way in SQL and the query', () => {
      const accented = service.create({ brand: 'claude', cli_session_id: 'search-accented-upper', title: 'CAFÉ notları' });
      expect(service.search('café').map((row) => row.id)).toEqual([accented.id]);
      expect(service.search('CAFÉ').map((row) => row.id)).toEqual([accented.id]);
    });

    it('matches Turkish uppercase letters in titles and messages and keeps snippet offsets aligned', () => {
      const uppercaseTitle = service.create({ brand: 'claude', cli_session_id: 'search-turkish-title-upper', title: 'ŞİFRE' });
      const lowercaseTitle = service.create({ brand: 'claude', cli_session_id: 'search-turkish-title-lower', title: 'şifre' });
      const uppercaseMessage = service.create({ brand: 'claude', cli_session_id: 'search-turkish-message-upper', title: 'unrelated' });
      const lowercaseMessage = service.create({ brand: 'claude', cli_session_id: 'search-turkish-message-lower', title: 'unrelated' });
      const mixedTitle = service.create({ brand: 'claude', cli_session_id: 'search-turkish-title-mixed', title: 'ÇöĞü' });
      const mixedMessage = service.create({ brand: 'claude', cli_session_id: 'search-turkish-message-mixed', title: 'unrelated' });
      service.replaceMessages(uppercaseMessage.id, [{ kind: 'user', text: 'başlangıç ŞİFRE içerik' }]);
      service.replaceMessages(lowercaseMessage.id, [{ kind: 'text', text: 'başlangıç şifre içerik' }]);
      service.replaceMessages(mixedMessage.id, [{ kind: 'user', text: 'başlangıç çÖğÜ içerik' }]);

      const upperTitleMatch = service.search('şifre').find((row) => row.id === uppercaseTitle.id)!.match;
      const lowerTitleMatch = service.search('ŞİFRE').find((row) => row.id === lowercaseTitle.id)!.match;
      const upperMessageMatch = service.search('şifre').find((row) => row.id === uppercaseMessage.id)!.match;
      const lowerMessageMatch = service.search('ŞİFRE').find((row) => row.id === lowercaseMessage.id)!.match;
      const mixedTitleMatch = service.search('ÇÖĞÜ').find((row) => row.id === mixedTitle.id)!.match;
      const mixedMessageMatch = service.search('çöğü').find((row) => row.id === mixedMessage.id)!.match;

      expect(upperTitleMatch.kind).toBe('title');
      expect(lowerTitleMatch.kind).toBe('title');
      expect(upperMessageMatch.kind).toBe('message');
      expect(lowerMessageMatch.kind).toBe('message');
      expect(mixedTitleMatch.kind).toBe('title');
      expect(mixedMessageMatch.kind).toBe('message');
      for (const match of [upperTitleMatch, lowerTitleMatch, upperMessageMatch, lowerMessageMatch]) {
        expect(match.snippet.slice(match.match_start, match.match_start + match.match_length).toLocaleLowerCase('tr-TR'))
          .toBe('şifre');
      }
      expect(mixedTitleMatch.snippet.slice(mixedTitleMatch.match_start, mixedTitleMatch.match_start + mixedTitleMatch.match_length)
        .toLocaleLowerCase('tr-TR')).toBe('çöğü');
      expect(mixedMessageMatch.snippet.slice(mixedMessageMatch.match_start, mixedMessageMatch.match_start + mixedMessageMatch.match_length)
        .toLocaleLowerCase('tr-TR')).toBe('çöğü');
    });

    it('defaults to 30 and caps the requested result count at 50', () => {
      for (let index = 0; index < 51; index += 1) {
        service.create({ brand: 'claude', cli_session_id: `search-limit-${index}`, title: `needle ${index}` });
      }

      expect(service.search('needle')).toHaveLength(30);
      expect(service.search('needle', 2)).toHaveLength(2);
      expect(service.search('needle', 100)).toHaveLength(50);
    });

    it('rejects blank and overlong queries', () => {
      expect(() => service.search('   ')).toThrow(BadRequestException);
      expect(() => service.search('a'.repeat(201))).toThrow(BadRequestException);
    });
  });

  // --- H7.2f: the list follows the last activity ---

  describe('last activity', () => {
    const at = (second: number) => jest.setSystemTime(new Date(Date.UTC(2026, 11, 13, 9, 0, second)));
    const activityOf = (id: number) => db.select({ at: chatSessions.last_activity_at }).from(chatSessions).where(eq(chatSessions.id, id)).get()!.at;
    const make = (cli: string) => service.create({ brand: 'claude', cli_session_id: cli, title: cli });

    beforeEach(() => { jest.useFakeTimers(); at(0); });
    afterEach(() => jest.useRealTimers());

    it('moves a chat on a new message, not on a rewrite that adds nothing', () => {
      const chat = make('a');
      at(10);
      service.replaceMessages(chat.id, [{ kind: 'user', text: 'merhaba' }]);
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 10)));
      at(20);
      service.replaceMessages(chat.id, [{ kind: 'user', text: 'merhaba' }]);
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 10)));
      at(30);
      service.replaceMessages(chat.id, [{ kind: 'user', text: 'merhaba' }, { kind: 'text', text: 'selam' }]);
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 30)));
      at(40);
      service.replaceMessages(chat.id, [{ kind: 'user', text: 'merhaba' }, { kind: 'text', text: 'selam, nasılsın' }]);
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 40)));
    });

    it('moves a chat when only the last row\'s output, input or attachments change', () => {
      const chat = make('a');
      const rows = (extra: Record<string, unknown>) => [{ kind: 'user', text: 'bir' }, { kind: 'tool', text: 'x', ...extra }] as never;
      service.replaceMessages(chat.id, rows({ output: 'a' }));
      for (const [second, extra] of [[10, { output: 'b' }], [20, { input: '{"k":1}' }], [30, { attachments: [{ id: 'a'.repeat(32), name: 'f.png', kind: 'image', mime: 'image/png', size: 1 }] }]] as const) {
        at(second);
        service.replaceMessages(chat.id, rows(extra));
        expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, second)));
      }
      at(40);
      service.replaceMessages(chat.id, rows({ attachments: [{ id: 'a'.repeat(32), name: 'f.png', kind: 'image', mime: 'image/png', size: 1 }] }));
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 30)));
    });

    it('searches by last activity, so an old chat that woke up stays inside the limit', () => {
      const old = make('old');
      service.replaceMessages(old.id, [{ kind: 'user', text: 'needle eski' }]);
      at(5);
      const fresh = make('fresh');
      service.replaceMessages(fresh.id, [{ kind: 'user', text: 'needle yeni' }]);
      at(100);
      service.replaceMessages(old.id, [{ kind: 'user', text: 'needle eski' }, { kind: 'text', text: 'needle cevap' }]);
      const found = service.search('needle', 1);
      expect(found.map((row) => row.id)).toEqual([old.id]);
      expect(found[0].last_activity_at).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 1, 40)));
      expect(service.search('needle').map((row) => row.id)).toEqual([old.id, fresh.id]);
    });

    it('moves a chat on a guarded append too', () => {
      const chat = make('a');
      const head = service.replaceMessages(chat.id, [{ kind: 'user', text: 'bir' }]);
      at(50);
      service.patchMessages(chat.id, { from_seq: 1, items: [{ kind: 'text', text: 'iki' }], expected_count: head.count, expected_last_id: head.last_id });
      expect(activityOf(chat.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 0, 50)));
    });

    it('does not move a chat on a rename, a move, an approval mode or a read', () => {
      const chat = make('a');
      const project = service.createChatProject({ name: 'P', icon: 'folder', color: 'blue' });
      service.replaceMessages(chat.id, [{ kind: 'user', text: 'bir' }]);
      const settled = activityOf(chat.id);
      at(60);
      service.updateSession(chat.id, { chat_project_id: project.id });
      service.updateSession(chat.id, { approval_mode: 'full_auto' });
      service.getMessages(chat.id);
      expect(activityOf(chat.id)).toEqual(settled);
    });

    it('lists by last activity, newest first, and by id when they are equal', () => {
      const first = make('first');
      at(1);
      const second = make('second');
      at(2);
      const third = make('third');
      expect(service.list().map((row) => row.id)).toEqual([third.id, second.id, first.id]);
      at(100);
      service.replaceMessages(first.id, [{ kind: 'user', text: 'yeni' }]);
      expect(service.list().map((row) => row.id)).toEqual([first.id, third.id, second.id]);
      expect(service.list()[0].last_activity_at).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 1, 40)));
      // Same instant: the later id leads, every time.
      service.replaceMessages(second.id, [{ kind: 'user', text: 'aynı an' }]);
      expect(service.list().slice(0, 2).map((row) => row.id)).toEqual([second.id, first.id]);
    });

    it('sorts a chat project\'s chats the same way, and falls back to created_at without a value', () => {
      const project = service.createChatProject({ name: 'P', icon: 'folder', color: 'blue' });
      const old = service.create({ brand: 'claude', cli_session_id: 'old', title: 'old', chat_project_id: project.id });
      at(5);
      const fresh = service.create({ brand: 'claude', cli_session_id: 'fresh', title: 'fresh', chat_project_id: project.id });
      db.update(chatSessions).set({ last_activity_at: null }).run();
      expect(service.listChatProjectSessions(project.id).map((row) => row.id)).toEqual([fresh.id, old.id]);
      at(90);
      service.replaceMessages(old.id, [{ kind: 'user', text: 'yeni' }]);
      expect(service.listChatProjectSessions(project.id).map((row) => row.id)).toEqual([old.id, fresh.id]);
    });

    it('stamps a finalized chat when its first turn lands', () => {
      const reserved = service.reserve({ brand: 'claude', title: 'x' });
      at(70);
      service.finalize(reserved.id, { cli_session_id: 'real' });
      expect(activityOf(reserved.id)).toEqual(new Date(Date.UTC(2026, 11, 13, 9, 1, 10)));
    });
  });

  // --- Amadeus#27 6a-4: change log ---

  it('records session creation, message flushes and removal', () => {
    const session = service.create({
      brand: 'claude',
      cli_session_id: 'cli-1',
      title: 'merhaba',
    });
    service.replaceMessages(session.id, [{ kind: 'user', text: 'merhaba' }]);
    service.remove(session.id);

    expect(events.since(0).events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['chat_sessions', String(session.id), 'created'],
      ['chat_sessions', String(session.id), 'updated'],
      ['chat_sessions', String(session.id), 'deleted'],
    ]);
  });

  describe('reserved sessions', () => {
    const reserve = (title = 'merhaba') => service.reserve({ brand: 'claude', title });

    it('hands out an id before any cli_session_id exists, without showing the row anywhere', () => {
      const chatProject = service.createChatProject({ name: 'P', icon: 'folder', color: 'blue' });
      const reserved = service.reserve({ brand: 'claude', title: 'merhaba', chat_project_id: chatProject.id });
      expect(reserved.id).toBeGreaterThan(0);
      expect(service.list()).toEqual([]);
      expect(service.search('merhaba')).toEqual([]);
      expect(service.listChatProjectSessions(chatProject.id)).toEqual([]);
      expect(events.since(0).events.filter((e) => e.collection === 'chat_sessions')).toEqual([]);
    });

    it('validates the target like create does', () => {
      expect(() => service.reserve({ brand: '', title: 'x' })).toThrow(BadRequestException);
      expect(() => service.reserve({ brand: 'claude', title: '' })).toThrow(BadRequestException);
      expect(() => service.reserve({ brand: 'claude', title: 'x', approval_mode: 'nope' })).toThrow(BadRequestException);
      expect(() => service.reserve({ brand: 'claude', title: 'x', agent_id: 'a', model: 'm' })).toThrow(BadRequestException);
    });

    it('finalize makes it an ordinary session with the real cli id, keeping its id, target and title', () => {
      const reserved = service.reserve({ brand: 'codex', title: 'merhaba', model: 'gpt', approval_mode: 'ask', parent_session_id: 9 });
      const row = service.finalize(reserved.id, { cli_session_id: 'cli-real' });
      expect(row).toMatchObject({ id: reserved.id, cli_session_id: 'cli-real', brand: 'codex', model: 'gpt',
        approval_mode: 'ask', title: 'merhaba', parent_session_id: 9 });
      expect(service.list().map((r) => r.id)).toEqual([reserved.id]);
      expect(service.search('merhaba').map((r) => r.id)).toEqual([reserved.id]);
      expect(events.since(0).events.map((e) => [e.entity_id, e.kind])).toEqual([[String(reserved.id), 'created']]);
    });

    it('finalize stamps the completion time, so list order is the same as when create ran at the end of the turn', () => {
      jest.useFakeTimers().setSystemTime(new Date('2026-10-01T00:00:00.000Z'));
      try {
        const reserved = reserve('first');
        jest.setSystemTime(new Date('2026-10-01T00:00:05.000Z'));
        const other = service.create({ brand: 'claude', cli_session_id: 'o', title: 'other' });
        jest.setSystemTime(new Date('2026-10-01T00:00:09.000Z'));
        service.finalize(reserved.id, { cli_session_id: 'cli-1' });
        expect(service.list().map((r) => r.id)).toEqual([reserved.id, other.id]);
      } finally { jest.useRealTimers(); }
    });

    it('finalize is idempotent for the same cli id and refuses a different one', () => {
      const reserved = reserve();
      const first = service.finalize(reserved.id, { cli_session_id: 'cli-1' });
      expect(service.finalize(reserved.id, { cli_session_id: 'cli-1' })).toEqual(first);
      expect(() => service.finalize(reserved.id, { cli_session_id: 'cli-2' })).toThrow(ConflictException);
      expect(() => service.finalize(reserved.id, { cli_session_id: '' })).toThrow(BadRequestException);
    });

    it('finalize does not touch a session that was created the ordinary way', () => {
      const ordinary = service.create({ brand: 'claude', cli_session_id: 'cli-x', title: 'x' });
      expect(() => service.finalize(ordinary.id, { cli_session_id: 'cli-y' })).toThrow(ConflictException);
      expect(service.list()[0].cli_session_id).toBe('cli-x');
      expect(() => service.finalize(999, { cli_session_id: 'a' })).toThrow(NotFoundException);
    });

    it('a reserved row can be removed, and removal records nothing for a row nobody saw', () => {
      const reserved = reserve();
      service.remove(reserved.id);
      expect(() => service.finalize(reserved.id, { cli_session_id: 'a' })).toThrow(NotFoundException);
      expect(events.since(0).events.filter((e) => e.collection === 'chat_sessions')).toEqual([]);
    });

    it('drops reservations that were never finalized after a day, but never a finalized or fresh one', () => {
      jest.useFakeTimers().setSystemTime(new Date('2026-10-01T00:00:00.000Z'));
      try {
        const stale = reserve('stale');
        const kept = reserve('kept');
        service.finalize(kept.id, { cli_session_id: 'cli-kept' });
        jest.setSystemTime(new Date('2026-10-01T23:00:00.000Z'));
        const fresh = reserve('fresh');
        jest.setSystemTime(new Date('2026-10-02T00:30:00.000Z'));
        reserve('trigger');
        expect(() => service.finalize(stale.id, { cli_session_id: 'late' })).toThrow(NotFoundException);
        expect(service.finalize(fresh.id, { cli_session_id: 'cli-fresh' }).id).toBe(fresh.id);
        expect(service.list().map((r) => r.id).sort()).toEqual([kept.id, fresh.id].sort());
      } finally { jest.useRealTimers(); }
    });
  });

  describe('chat projects', () => {
    it('orders by accepted activity and uses historical sessions with user messages as a fallback', () => {
      jest.useFakeTimers().setSystemTime(new Date('2026-10-01T00:00:00Z'));
      try {
        const first = service.createChatProject({ name: 'First', icon: 'folder', color: 'blue' });
        jest.setSystemTime(new Date('2026-10-01T00:00:01Z'));
        const second = service.createChatProject({ name: 'Second', icon: 'folder', color: 'blue' });
        expect(service.listChatProjects().map((p) => p.id)).toEqual([second.id, first.id]);
        jest.setSystemTime(new Date('2026-10-01T00:00:02Z'));
        const session = service.create({ brand: 'claude', cli_session_id: 'historical', title: 'Historical', chat_project_id: first.id });
        expect(service.listChatProjects().map((p) => p.id)).toEqual([second.id, first.id]);
        service.replaceMessages(session.id, [{ kind: 'user', text: 'hello' }]);
        expect(service.listChatProjects().map((p) => p.id)).toEqual([first.id, second.id]);
        jest.setSystemTime(new Date('2026-10-01T00:00:03Z'));
        service.touchChatProject(second.id);
        expect(service.listChatProjects().map((p) => p.id)).toEqual([second.id, first.id]);
        expect(events.since(0).events.filter((e) => e.collection === 'chat_projects').map((e) => e.kind))
          .toEqual(['created', 'created', 'updated']);
        expect(() => service.touchChatProject(999999)).toThrow(NotFoundException);
      } finally { jest.useRealTimers(); }
    });

    it('supports CRUD, partial updates, and newest-updated-first ordering', () => {
      jest.useFakeTimers().setSystemTime(new Date('2026-10-01T00:00:00.000Z'));
      const first = service.createChatProject({ name: 'First', icon: 'folder', color: 'blue' });
      jest.setSystemTime(new Date('2026-10-01T00:00:01.000Z'));
      const second = service.createChatProject({ name: 'Second', icon: 'code', color: 'green' });
      jest.setSystemTime(new Date('2026-10-01T00:00:02.000Z'));
      const updated = service.updateChatProject(first.id, { name: 'Renamed', instructions: 'Keep it concise.' });

      expect(updated).toMatchObject({
        id: first.id, name: 'Renamed', icon: 'folder', color: 'blue', instructions: 'Keep it concise.',
      });
      expect(service.getChatProject(first.id)).toEqual(updated);
      expect(service.listChatProjects().map((project) => project.id)).toEqual([first.id, second.id]);
      expect(events.since(0).events.map((event) => [event.collection, event.kind])).toEqual([
        ['chat_projects', 'created'],
        ['chat_projects', 'created'],
        ['chat_projects', 'updated'],
      ]);
      jest.useRealTimers();
    });

    it('returns linked repository details and prevents sharing a repo between chat projects', () => {
      const repo = db.insert(projects).values({
        name: 'Amadeus', repo_path: '/workspace/amadeus', vault_note: '',
        github_url: 'https://github.com/example/amadeus', default_branch: 'main',
      }).returning().get();
      const otherRepo = db.insert(projects).values({
        name: 'Gateway', repo_path: '/workspace/gateway', vault_note: '',
      }).returning().get();
      const first = service.createChatProject({
        name: 'Amadeus chats', icon: 'folder', color: 'gray', repo_id: repo.id,
      });
      const second = service.createChatProject({ name: 'Other chats', icon: 'code', color: 'blue' });

      expect(first).toMatchObject({
        repo_id: repo.id,
        repo: {
          id: repo.id,
          name: 'Amadeus',
          repo_path: '/workspace/amadeus',
          github_url: 'https://github.com/example/amadeus',
          default_branch: 'main',
        },
      });
      expect(service.getChatProject(first.id)).toEqual(first);
      expect(service.listChatProjects().find((row) => row.id === first.id)).toEqual(first);
      expect(() => service.createChatProject({
        name: 'Duplicate', icon: 'folder', color: 'gray', repo_id: repo.id,
      })).toThrow(ConflictException);
      expect(() => service.createChatProject({
        name: 'Missing repo', icon: 'folder', color: 'gray', repo_id: 999,
      })).toThrow(ConflictException);

      const attached = service.updateChatProject(second.id, { repo_id: otherRepo.id });
      expect(attached).toMatchObject({ repo_id: otherRepo.id, repo: { id: otherRepo.id, name: 'Gateway' } });
      expect(() => service.updateChatProject(second.id, { repo_id: repo.id })).toThrow(ConflictException);
      expect(service.updateChatProject(second.id, { repo_id: null }))
        .toMatchObject({ repo_id: null, repo: null });
    });

    it('validates project names, icons, colors, and instructions on create and patch', () => {
      const valid = { name: 'Valid', icon: 'folder' as const, color: 'blue' as const };
      expect(() => service.createChatProject({ ...valid, name: '  ' })).toThrow(BadRequestException);
      expect(() => service.createChatProject({ ...valid, name: 'x'.repeat(81) })).toThrow(BadRequestException);
      expect(() => service.createChatProject({ ...valid, icon: 'unknown' as never })).toThrow(BadRequestException);
      expect(() => service.createChatProject({ ...valid, color: 'cyan' as never })).toThrow(BadRequestException);
      expect(() => service.createChatProject({ ...valid, instructions: 'x'.repeat(8001) })).toThrow(BadRequestException);

      const project = service.createChatProject(valid);
      expect(() => service.updateChatProject(project.id, { name: '' })).toThrow(BadRequestException);
      expect(() => service.updateChatProject(project.id, { instructions: 'x'.repeat(8001) }))
        .toThrow(BadRequestException);
      expect(() => service.updateChatProject(project.id, {})).toThrow(BadRequestException);
      expect(() => service.getChatProject(999)).toThrow(NotFoundException);
    });

    it('includes the latest user/text message preview and truncates it to 160 characters', () => {
      const project = service.createChatProject({ name: 'Preview', icon: 'folder', color: 'blue' });
      const regular = service.create({
        brand: 'claude', cli_session_id: 'project-preview', title: 'Preview chat', chat_project_id: project.id,
      });
      service.replaceMessages(regular.id, [
        { kind: 'user', text: 'Older user message' },
        { kind: 'tool', text: 'Hidden tool output' },
        { kind: 'thinking', text: 'Hidden reasoning' },
        { kind: 'text', text: 'Newest\npreview' },
        { kind: 'tool', text: 'Later tool output' },
        { kind: 'thinking', text: 'Later reasoning' },
      ]);
      const longSession = service.create({
        brand: 'claude', cli_session_id: 'project-preview-long', title: 'Long preview', chat_project_id: project.id,
      });
      service.replaceMessages(longSession.id, [{ kind: 'user', text: `${'x'.repeat(158)}🙂tail` }]);

      const sessions = service.listChatProjectSessions(project.id);
      expect(sessions.find((row) => row.id === regular.id)?.last_message_preview).toBe('Newest preview');
      const longPreview = sessions.find((row) => row.id === longSession.id)?.last_message_preview;
      expect(longPreview).toBe(`${'x'.repeat(158)}🙂…`);
      expect(Array.from(longPreview ?? '')).toHaveLength(160);
    });

    it('filters project messages before ranking them in the query plan', () => {
      const query = (service as unknown as {
        buildChatProjectSessionsQuery: (projectId: number) => SQLWrapper;
      }).buildChatProjectSessionsQuery(1);
      const compiledQuery = (query as unknown as {
        toSQL: () => { sql: string; params: unknown[] };
      }).toSQL();
      const plan = db.$client.prepare(`EXPLAIN QUERY PLAN ${compiledQuery.sql}`)
        .all(...compiledQuery.params) as Array<{ detail: string }>;
      const planText = plan.map((row) => row.detail).join('\n');

      expect(planText).not.toMatch(/CORRELATED SCALAR SUBQUERY/i);
      expect(planText).toMatch(/LIST SUBQUERY/i);
      expect(planText).toMatch(/chat_sessions/i);
      expect(plan.map((row) => row.detail).filter((detail) => /SCAN chat_messages/i.test(detail))).toHaveLength(1);
    });

    it('leaves sessions and the linked repo in place, clears chat grouping, and emits events on delete', () => {
      const repo = db.insert(projects).values({
        name: 'Keep repo', repo_path: '/workspace/keep-repo', vault_note: '',
      }).returning().get();
      const project = service.createChatProject({
        name: 'Keep chats', icon: 'book', color: 'purple', repo_id: repo.id,
      });
      const session = service.create({
        brand: 'claude', cli_session_id: 'project-delete', title: 'Still here',
        project_id: repo.id, chat_project_id: project.id,
      });

      service.removeChatProject(project.id);

      expect(service.list()).toHaveLength(1);
      expect(service.list()[0]).toMatchObject({ id: session.id, project_id: repo.id, chat_project_id: null });
      expect(db.select().from(projects).where(eq(projects.id, repo.id)).get()).toBeDefined();
      expect(() => service.getChatProject(project.id)).toThrow(NotFoundException);
      expect(events.since(0).events.map((event) => [event.collection, event.entity_id, event.kind])).toEqual([
        ['chat_projects', String(project.id), 'created'],
        ['chat_sessions', String(session.id), 'created'],
        ['chat_projects', String(project.id), 'deleted'],
        ['chat_sessions', String(session.id), 'updated'],
      ]);
    });

    it('deletes project sources and their FTS matches in the project transaction', () => {
      const previousSourcesDir = process.env.AMADEUS_PROJECT_SOURCES_DIR;
      const sourcesDir = mkdtempSync(join(tmpdir(), 'amadeus-chat-project-sources-test-'));
      process.env.AMADEUS_PROJECT_SOURCES_DIR = sourcesDir;
      try {
        const project = service.createChatProject({ name: 'With sources', icon: 'book', color: 'blue' });
        const sources = new ProjectSourcesService(db);
        const source = sources.addText(project.id, { title: 'Project notes', text: 'searchable project source' });
        expect(sources.search(project.id, 'searchable')).toHaveLength(1);

        service.removeChatProject(project.id);

        expect(() => sources.get(project.id, source.id)).toThrow(NotFoundException);
        expect(db.$client.prepare(`
          SELECT count(*) AS count FROM project_source_fts
          WHERE project_source_fts MATCH ?
        `).get('"searchable"')).toEqual({ count: 0 });
      } finally {
        if (previousSourcesDir === undefined) delete process.env.AMADEUS_PROJECT_SOURCES_DIR;
        else process.env.AMADEUS_PROJECT_SOURCES_DIR = previousSourcesDir;
        rmSync(sourcesDir, { recursive: true, force: true });
      }
    });

    it('derives the repo on session create, rejects contradictions, and keeps workdir when moving chats', () => {
      const repo = db.insert(projects).values({
        name: 'Repo', repo_path: '/workspace/repo', vault_note: '',
      }).returning().get();
      const otherRepo = db.insert(projects).values({
        name: 'Other repo', repo_path: '/workspace/other', vault_note: '',
      }).returning().get();
      const first = service.createChatProject({ name: 'First', icon: 'folder', color: 'blue' });
      const second = service.createChatProject({ name: 'Second', icon: 'code', color: 'green' });
      service.updateChatProject(first.id, { repo_id: repo.id });
      expect(() => service.create({
        brand: 'claude', cli_session_id: 'missing-project', title: 'Bad', chat_project_id: 999,
      })).toThrow(BadRequestException);
      expect(() => service.create({
        brand: 'claude', cli_session_id: 'contradictory-project', title: 'Bad',
        project_id: otherRepo.id, chat_project_id: first.id,
      })).toThrow(BadRequestException);

      const session = service.create({
        brand: 'claude', cli_session_id: 'move-project', title: 'Move me', chat_project_id: first.id,
      });
      expect(session).toMatchObject({ chat_project_id: first.id, project_id: repo.id });
      expect(service.create({
        brand: 'claude', cli_session_id: 'null-project', title: 'Null', project_id: null, chat_project_id: first.id,
      })).toMatchObject({ chat_project_id: first.id, project_id: repo.id });
      expect(service.create({
        brand: 'claude', cli_session_id: 'adhoc-in-project', title: 'Adhoc', project_id: null,
        adhoc_workdir: '/elsewhere', chat_project_id: first.id,
      })).toMatchObject({ chat_project_id: first.id, project_id: null, adhoc_workdir: '/elsewhere' });
      const explicitSameRepo = service.create({
        brand: 'claude', cli_session_id: 'same-project', title: 'Same repo',
        project_id: repo.id, chat_project_id: first.id,
      });
      expect(explicitSameRepo.project_id).toBe(repo.id);
      expect(service.list().find((row) => row.id === session.id)?.chat_project_id).toBe(first.id);
      expect(service.updateSessionChatProject(session.id, second.id).chat_project_id).toBe(second.id);
      expect(service.listChatProjectSessions(second.id).map((row) => row.id)).toEqual([session.id]);
      expect(service.list().find((row) => row.id === session.id)?.project_id).toBe(repo.id);
      expect(service.updateSessionChatProject(session.id, null).chat_project_id).toBeNull();
      expect(() => service.updateSessionChatProject(session.id, 999)).toThrow(BadRequestException);
      expect(() => service.updateSessionChatProject(session.id, undefined)).toThrow(BadRequestException);
    });
  });

  it.each([false, true])('applies 0039 with existing sessions present: %s', (hasSession) => {
    const sqlite = new Database(':memory:');
    sqlite.exec(`
      CREATE TABLE chat_sessions (
        id INTEGER PRIMARY KEY AUTOINCREMENT NOT NULL,
        agent_id TEXT,
        brand TEXT NOT NULL,
        project_id INTEGER,
        adhoc_workdir TEXT,
        cli_session_id TEXT NOT NULL,
        title TEXT NOT NULL,
        created_at INTEGER NOT NULL
      );
    `);
    if (hasSession) {
      sqlite.prepare(`INSERT INTO chat_sessions
        (agent_id, brand, project_id, adhoc_workdir, cli_session_id, title, created_at)
        VALUES (NULL, 'claude', NULL, NULL, 'migration-session', 'Existing chat', 10)`)
        .run();
    }
    const migration = readFileSync(
      resolve(__dirname, '../../drizzle/0039_tiny_ben_parker.sql'),
      'utf8',
    );

    expect(() => sqlite.exec(migration)).not.toThrow();
    expect(sqlite.prepare("SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'chat_projects'").get())
      .toEqual({ name: 'chat_projects' });
    expect(sqlite.prepare('PRAGMA table_info(chat_sessions)').all()).toEqual(expect.arrayContaining([
      expect.objectContaining({ name: 'chat_project_id', notnull: 0 }),
    ]));
    expect(sqlite.prepare('SELECT id, cli_session_id, title, chat_project_id FROM chat_sessions').all()).toEqual(
      hasSession ? [{ id: 1, cli_session_id: 'migration-session', title: 'Existing chat', chat_project_id: null }] : [],
    );
    sqlite.close();
  });

  it('applies 0040 to empty project, chat-project, and session tables', () => {
    const sqlite = createLegacyProjectsChatSchema();
    const migration = readFileSync(resolve(__dirname, '../../drizzle/0040_unified_projects.sql'), 'utf8');

    expect(() => sqlite.exec(migration)).not.toThrow();
    expect(sqlite.prepare('SELECT COUNT(*) AS count FROM chat_projects').get()).toEqual({ count: 0 });
    expect(sqlite.prepare('SELECT COUNT(*) AS count FROM chat_sessions').get()).toEqual({ count: 0 });
    expect(sqlite.prepare('PRAGMA table_info(chat_projects)').all()).toEqual(expect.arrayContaining([
      expect.objectContaining({ name: 'repo_id', notnull: 0 }),
    ]));
    sqlite.close();
  });

  it('migrates repo chats once, preserves existing grouping and adhoc workdirs, and is idempotent', () => {
    const sqlite = createLegacyProjectsChatSchema();
    sqlite.exec(`
      INSERT INTO projects (id, name, repo_path, vault_note) VALUES
        (1, 'First repo', '/repo/first', ''),
        (2, 'Second repo', '/repo/second', '');
      INSERT INTO chat_projects (id, name, icon, color, instructions, created_at, updated_at)
        VALUES (90, 'Existing chat project', 'book', 'purple', '', 10, 10);
      INSERT INTO chat_sessions
        (id, agent_id, brand, project_id, chat_project_id, adhoc_workdir, cli_session_id, title, created_at)
        VALUES
          (1, NULL, 'claude', 1, NULL, NULL, 'repo-chat-one', 'Repo chat one', 10),
          (2, NULL, 'claude', 2, NULL, NULL, 'repo-chat-two', 'Repo chat two', 10),
          (3, NULL, 'claude', 1, 90, NULL, 'already-grouped', 'Already grouped', 10),
          (4, NULL, 'claude', NULL, NULL, '/adhoc/workdir', 'adhoc-chat', 'Adhoc chat', 10);
    `);
    const migration = readFileSync(resolve(__dirname, '../../drizzle/0040_unified_projects.sql'), 'utf8');

    sqlite.exec(migration);
    const migratedProjects = sqlite.prepare(`
      SELECT id, repo_id, name, icon, color, instructions, created_at, updated_at
      FROM chat_projects WHERE repo_id IS NOT NULL ORDER BY repo_id
    `).all() as Array<{
      id: number; repo_id: number; name: string; icon: string; color: string; instructions: string;
      created_at: number; updated_at: number;
    }>;
    expect(migratedProjects).toHaveLength(2);
    expect(migratedProjects.map(({ repo_id, name, icon, color, instructions }) => ({
      repo_id, name, icon, color, instructions,
    }))).toEqual([
      { repo_id: 1, name: 'First repo', icon: 'folder', color: 'gray', instructions: '' },
      { repo_id: 2, name: 'Second repo', icon: 'folder', color: 'gray', instructions: '' },
    ]);
    expect(migratedProjects.every(({ created_at, updated_at }) => created_at > 0 && updated_at > 0)).toBe(true);

    const dataMigration = migration.split('--> statement-breakpoint').slice(2).join('');
    expect(() => sqlite.exec(dataMigration)).not.toThrow();
    expect(() => sqlite.exec(dataMigration)).not.toThrow();
    expect(sqlite.prepare('SELECT COUNT(*) AS count FROM chat_projects').get()).toEqual({ count: 3 });
    expect(sqlite.prepare(`
      SELECT id, project_id, chat_project_id, adhoc_workdir FROM chat_sessions ORDER BY id
    `).all()).toEqual([
      { id: 1, project_id: 1, chat_project_id: migratedProjects[0].id, adhoc_workdir: null },
      { id: 2, project_id: 2, chat_project_id: migratedProjects[1].id, adhoc_workdir: null },
      { id: 3, project_id: 1, chat_project_id: 90, adhoc_workdir: null },
      { id: 4, project_id: null, chat_project_id: null, adhoc_workdir: '/adhoc/workdir' },
    ]);
    sqlite.close();
  });

  it('create() inserts a chat session and returns it with a generated id', () => {
    const row = service.create({
      agent_id: 'hera',
      brand: 'claude',
      project_id: 1,
      cli_session_id: 'sess-abc',
      title: 'merhaba dünya',
    });

    expect(row.id).toEqual(expect.any(Number));
    expect(row.agent_id).toBe('hera');
    expect(row.brand).toBe('claude');
    expect(row.cli_session_id).toBe('sess-abc');
    expect(row.title).toBe('merhaba dünya');
    expect(service.list()).toHaveLength(1);
  });

  it('create() persists the selected model target including fast mode', () => {
    const row = service.create({
      brand: 'codex',
      model: 'gpt-6-codex',
      account_id: 'codex-main',
      effort: 'xhigh',
      fast: true,
      cli_session_id: 'sess-target',
      title: 'hedefi koru',
    });

    expect(row).toMatchObject({
      model: 'gpt-6-codex', account_id: 'codex-main', effort: 'xhigh', fast: true,
    });
    expect(service.list()[0]).toMatchObject({
      model: 'gpt-6-codex', account_id: 'codex-main', effort: 'xhigh', fast: true,
    });
  });

  it.each([
    ['claude', 'low'],
    ['claude', 'medium'],
    ['claude', 'high'],
    ['claude', 'xhigh'],
    ['claude', 'max'],
    ['codex', 'low'],
    ['codex', 'minimal'],
    ['codex', 'medium'],
    ['codex', 'high'],
    ['codex', 'xhigh'],
    ['codex', 'max'],
    ['codex', 'ultra'],
  ])('create() accepts %s effort %s', (brand, effort) => {
    const row = service.create({
      brand,
      effort,
      cli_session_id: `sess-${brand}-${effort}`,
      title: 'hedef',
    });

    expect(row.effort).toBe(effort);
  });

  it.each([
    ['claude', 'minimal'],
    ['claude', 'ultra'],
    ['ollama', 'low'],
  ])('create() rejects unsupported effort %s/%s with a Turkish error', (brand, effort) => {
    expect(() => service.create({
      brand,
      effort,
      cli_session_id: `sess-${brand}-${effort}`,
      title: 'hedef',
    })).toThrow('bu marka için efor seçimi geçersiz');
    expect(service.list()).toHaveLength(0);
  });

  it.each(['claude', 'codex'])('create() accepts fast mode for %s', (brand) => {
    const row = service.create({
      brand,
      fast: true,
      cli_session_id: `sess-${brand}-fast`,
      title: 'hızlı hedef',
    });

    expect(row.fast).toBe(true);
  });

  it('create() accepts false fast mode for unsupported brands but rejects true', () => {
    const row = service.create({
      brand: 'ollama',
      fast: false,
      cli_session_id: 'sess-ollama-not-fast',
      title: 'yerel hedef',
    });
    expect(row.fast).toBe(false);

    expect(() => service.create({
      brand: 'ollama',
      fast: true,
      cli_session_id: 'sess-ollama-fast',
      title: 'yerel hedef',
    })).toThrow('bu marka fast modunu desteklemiyor');
    expect(service.list()).toHaveLength(1);
  });

  it('create() rejects selected target fields for agent sessions', () => {
    const base = {
      agent_id: 'hera',
      brand: 'claude',
      cli_session_id: 'sess-agent-target',
      title: 'ajan hedefi',
    };

    expect(() => service.create({ ...base, model: 'claude-sonnet' }))
      .toThrow('agent_id ile model veya account_id kullanılamaz');
    expect(() => service.create({ ...base, account_id: 'claude-main' }))
      .toThrow('agent_id ile model veya account_id kullanılamaz');
    expect(() => service.create({ ...base, effort: 'high' }))
      .toThrow('bu marka için efor seçimi geçersiz');
    expect(() => service.create({ ...base, fast: true }))
      .toThrow('agent_id ile fast kullanılamaz');
    expect(service.list()).toHaveLength(0);
  });

  // H3.6d: an 'api' brand agent's chat keeps its effort (the gateway checks
  // it against the model's own list); a claude/codex agent, an unknown one or
  // a value of no effort's shape is refused as before.
  it('create() keeps an effort for an api brand agent only', () => {
    const now = new Date();
    db.insert(agents).values([
      { id: 'kirke', name: 'Kirke', persona: 'p', task: 't', brand: 'openrouter', created_at: now, updated_at: now },
      { id: 'hera', name: 'Hera', persona: 'p', task: 't', brand: 'claude', created_at: now, updated_at: now },
      { id: 'sage', name: 'Sage', persona: 'p', task: 't', brand: 'codex', created_at: now, updated_at: now },
    ]).run();
    const row = service.create({ agent_id: 'kirke', brand: 'openrouter', cli_session_id: 'sess-api-effort', title: 'api', effort: 'xhigh' });
    expect(row.effort).toBe('xhigh');
    expect(service.list().find((s) => s.id === row.id)?.effort).toBe('xhigh');

    for (const [agentId, effort] of [
      ['hera', 'high'], ['sage', 'high'], ['yok', 'high'],
      ['kirke', 'hi"gh'], ['kirke', 'x'.repeat(33)], ['kirke', ''],
    ] as const) {
      expect(() => service.create({ agent_id: agentId, brand: 'openrouter', cli_session_id: `sess-${agentId}-${effort.length}`, title: 't', effort }))
        .toThrow('bu marka için efor seçimi geçersiz');
    }
    expect(() => service.create({ agent_id: 'kirke', brand: 'openrouter', cli_session_id: 'sess-num', title: 't', effort: 7 as unknown as string }))
      .toThrow('bu marka için efor seçimi geçersiz');
    expect(() => service.create({ agent_id: 'kirke', brand: 'openrouter', cli_session_id: 'sess-fast', title: 't', fast: true }))
      .toThrow('agent_id ile fast kullanılamaz');
    expect(service.list()).toHaveLength(1);
  });

  it('create() validates the optional effort and fast fields', () => {
    const input = { brand: 'claude', cli_session_id: 'sess-target', title: 'hedef' };
    expect(() => service.create({ ...input, effort: 'extreme' })).toThrow(BadRequestException);
    expect(() => service.create({ ...input, fast: 'true' as unknown as boolean })).toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('create() defaults agent_id/project_id/adhoc_workdir/parent_session_id to null when omitted', () => {
    const row = service.create({
      brand: 'ollama',
      cli_session_id: 'sess-xyz',
      title: 'raw brand chat',
    });

    expect(row.agent_id).toBeNull();
    expect(row.project_id).toBeNull();
    expect(row.adhoc_workdir).toBeNull();
    expect(row.parent_session_id).toBeNull();
  });

  // Amadeus#19 Dilim 3 follow-up (dogfood 2026-08-31): edit+resend'in
  // doğurduğu fork satırının üst oturumla bağını taşıyabilmesi - sidebar'ın
  // ağaç render'ının dayandığı tek veri (ChatPage.tsx'in buildSessionTree'si).
  it('create() persists parent_session_id when given a real parent row', () => {
    const parent = service.create({
      brand: 'claude',
      cli_session_id: 'sess-parent',
      title: 'orijinal soru',
    });

    const child = service.create({
      brand: 'claude',
      cli_session_id: 'sess-child',
      title: 'düzenlenmiş soru',
      parent_session_id: parent.id,
    });

    expect(child.parent_session_id).toBe(parent.id);
    expect(service.list().find((s) => s.id === child.id)?.parent_session_id).toBe(parent.id);
  });

  it('create() truncates title to 60 characters', () => {
    const longTitle = 'a'.repeat(120);
    const row = service.create({
      brand: 'codex',
      cli_session_id: 'sess-long',
      title: longTitle,
    });

    expect(row.title).toHaveLength(60);
    expect(row.title).toBe('a'.repeat(60));
  });

  it('create() rejects a missing/blank required field', () => {
    expect(() =>
      service.create({ brand: '', cli_session_id: 'sess-1', title: 'X' }),
    ).toThrow(BadRequestException);
    expect(() =>
      service.create({ brand: 'claude', cli_session_id: '   ', title: 'X' }),
    ).toThrow(BadRequestException);
    expect(() =>
      service.create({ brand: 'claude', cli_session_id: 'sess-1', title: '' }),
    ).toThrow(BadRequestException);
    expect(service.list()).toHaveLength(0);
  });

  it('list() orders sessions newest-first', () => {
    jest.useFakeTimers().setSystemTime(new Date('2026-08-24T00:00:00.000Z'));
    const older = service.create({
      brand: 'claude',
      cli_session_id: 'sess-1',
      title: 'first',
    });

    jest.setSystemTime(new Date('2026-08-24T00:00:02.000Z'));
    const newer = service.create({
      brand: 'claude',
      cli_session_id: 'sess-2',
      title: 'second',
    });

    const rows = service.list();
    expect(rows.map((r) => r.id)).toEqual([newer.id, older.id]);

    jest.useRealTimers();
  });

  it('remove() deletes the chat session', () => {
    const created = service.create({
      brand: 'claude',
      cli_session_id: 'sess-1',
      title: 'X',
    });

    service.remove(created.id);

    expect(service.list()).toHaveLength(0);
  });

  it('remove() throws NotFoundException for an unknown id', () => {
    expect(() => service.remove(999)).toThrow(NotFoundException);
  });

  it('remove() atomically queues attachment ids with transcript deletion', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'sess-atomic', title: 'X' });
    const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'a.txt', kind: 'text' as const,
      mime: 'text/plain', size: 1 };
    service.replaceMessages(session.id, [{ kind: 'user', attachments: [attachment] }]);
    db.run(sql.raw("CREATE TRIGGER fail_chat_session_delete BEFORE DELETE ON chat_sessions BEGIN SELECT RAISE(ABORT, 'forced failure'); END;"));

    expect(() => service.remove(session.id)).toThrow('forced failure');
    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
    expect(service.getMessages(session.id)[0].attachments).toEqual([attachment]);
  });

  it('releaseDueAttachments() waits 24 hours before returning an unreferenced id', () => {
    const createdAt = new Date('2026-10-03T00:00:00.000Z');
    jest.useFakeTimers().setSystemTime(createdAt);
    const session = service.create({ brand: 'claude', cli_session_id: 'sess-delay', title: 'X' });
    const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'a.txt', kind: 'text' as const,
      mime: 'text/plain', size: 1 };
    service.replaceMessages(session.id, [{ kind: 'user', attachments: [attachment] }]);

    service.remove(session.id);

    expect(service.releaseDueAttachments(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS - 1))).toEqual([]);
    expect(service.releaseDueAttachments(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS))).toEqual([attachment.id]);
    jest.useRealTimers();
  });

  it('releaseDueAttachments() returns at most 100 ids and advances after successful ACKs', () => {
    const createdAt = new Date('2026-10-03T00:00:00.000Z');
    jest.useFakeTimers().setSystemTime(createdAt);
    const ids = Array.from({ length: ATTACHMENT_RELEASE_BATCH_SIZE * 2 + 5 }, (_, index) =>
      String(index).padStart(32, '0'));
    service.queueAttachmentRelease(ids);
    const dueAt = new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS);

    const first = service.releaseDueAttachments(dueAt);
    expect(first).toEqual(ids.slice(0, ATTACHMENT_RELEASE_BATCH_SIZE));
    service.acknowledgeReleasedAttachments(first);
    const second = service.releaseDueAttachments(dueAt);
    expect(second).toEqual(ids.slice(ATTACHMENT_RELEASE_BATCH_SIZE, ATTACHMENT_RELEASE_BATCH_SIZE * 2));
    service.acknowledgeReleasedAttachments(second);
    const last = service.releaseDueAttachments(dueAt);
    expect(last).toEqual(ids.slice(ATTACHMENT_RELEASE_BATCH_SIZE * 2));
    service.acknowledgeReleasedAttachments(last);

    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
    jest.useRealTimers();
  });

  it('releaseDueAttachments() skips referenced-only pages and still returns later releasable ids', () => {
    const createdAt = new Date('2026-10-03T00:00:00.000Z');
    jest.useFakeTimers().setSystemTime(createdAt);
    const session = service.create({ brand: 'claude', cli_session_id: 'sess-release-page', title: 'X' });
    const referencedIds = Array.from({ length: ATTACHMENT_RELEASE_BATCH_SIZE }, (_, index) =>
      String(index).padStart(32, '0'));
    const releasableId = 'z'.repeat(32);
    service.replaceMessages(session.id, referencedIds.map((id) => ({ kind: 'user', attachments: [{
      id, name: 'a.txt', kind: 'text' as const, mime: 'text/plain', size: 1,
    }] })));
    service.queueAttachmentRelease([...referencedIds, releasableId]);

    const due = service.releaseDueAttachments(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS));

    expect(due).toEqual([releasableId]);
    expect(db.select().from(chatAttachmentReleaseQueue).all().map(({ id }) => id)).toEqual([releasableId]);
    jest.useRealTimers();
  });

  it('queueAttachmentRelease() is idempotent and keeps attachments referenced by a saved parent', () => {
    const createdAt = new Date('2026-10-03T00:00:00.000Z');
    jest.useFakeTimers().setSystemTime(createdAt);
    const parent = service.create({ brand: 'claude', cli_session_id: 'parent-kept', title: 'Ana' });
    const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ortak.txt', kind: 'text' as const,
      mime: 'text/plain', size: 10 };
    service.replaceMessages(parent.id, [{ kind: 'user', attachments: [attachment] }]);

    service.queueAttachmentRelease([attachment.id]);
    service.queueAttachmentRelease([attachment.id, attachment.id]);
    jest.setSystemTime(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS));

    expect(service.releaseDueAttachments()).toEqual([]);
    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
    expect(service.getMessages(parent.id)[0].attachments).toEqual([attachment]);
    jest.useRealTimers();
  });

  it('refreshes queued_at when deleting another session queues the same attachment again', () => {
    const firstQueuedAt = new Date('2026-10-03T00:00:00.000Z');
    jest.useFakeTimers().setSystemTime(firstQueuedAt);
    const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'shared.txt', kind: 'text' as const,
      mime: 'text/plain', size: 10 };
    const first = service.create({ brand: 'claude', cli_session_id: 'first-shared-ref', title: 'İlk' });
    const second = service.create({ brand: 'claude', cli_session_id: 'second-shared-ref', title: 'İkinci' });
    service.replaceMessages(first.id, [{ kind: 'user', attachments: [attachment] }]);
    service.replaceMessages(second.id, [{ kind: 'user', attachments: [attachment] }]);

    service.remove(first.id);
    const secondQueuedAt = new Date(firstQueuedAt.getTime() + 23 * 60 * 60 * 1000);
    jest.setSystemTime(secondQueuedAt);
    service.remove(second.id);

    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([
      { id: attachment.id, queued_at: secondQueuedAt },
    ]);
    expect(service.releaseDueAttachments(new Date(firstQueuedAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS))).toEqual([]);
    expect(service.releaseDueAttachments(new Date(secondQueuedAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS)))
      .toEqual([attachment.id]);
    jest.useRealTimers();
  });

  describe('getMessages / replaceMessages (Amadeus#19 Dilim 1)', () => {
    it('getMessages() returns an empty array for a session with no messages yet', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      expect(service.getMessages(session.id)).toEqual([]);
    });

    it('getMessages() throws NotFoundException for an unknown session id', () => {
      expect(() => service.getMessages(999)).toThrow(NotFoundException);
    });

    it('replaceMessages() throws NotFoundException for an unknown session id', () => {
      expect(() => service.replaceMessages(999, [])).toThrow(NotFoundException);
    });

    it('replaceMessages() then getMessages() round-trips every field, in order', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      service.replaceMessages(session.id, [
        { kind: 'user', text: 'merhaba', attachments: [{ id: '0123456789abcdefghijklmnopqrstuv',
          name: 'ekran.png', kind: 'image', mime: 'image/png', size: 4096 }] },
        { kind: 'tool', tool: 'Bash', input: { command: 'ls' }, output: 'a.txt', is_error: false },
        { kind: 'done', cost_usd: 0.0031, input_tokens: 512, output_tokens: 128 },
      ]);

      expect(service.getMessages(session.id)).toEqual([
        {
          id: `stored:${session.id}:1`,
          kind: 'user',
          text: 'merhaba',
          tool: null,
          input: undefined,
          output: null,
          is_error: null,
          cost_usd: null,
          input_tokens: null,
          output_tokens: null,
          attachments: [{ id: '0123456789abcdefghijklmnopqrstuv',
            name: 'ekran.png', kind: 'image', mime: 'image/png', size: 4096 }],
        },
        {
          id: `stored:${session.id}:2`,
          kind: 'tool',
          text: null,
          tool: 'Bash',
          input: { command: 'ls' },
          output: 'a.txt',
          is_error: false,
          cost_usd: null,
          input_tokens: null,
          output_tokens: null,
        },
        {
          id: `stored:${session.id}:3`,
          kind: 'done',
          text: null,
          tool: null,
          input: undefined,
          output: null,
          is_error: null,
          cost_usd: 0.0031,
          input_tokens: 512,
          output_tokens: 128,
        },
      ]);
    });

    it('rejects duplicate or malformed attachment metadata before replacing messages', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ekran.png',
        kind: 'image' as const, mime: 'image/png', size: 4096 };
      expect(() => service.replaceMessages(session.id, [{ kind: 'user', attachments: [attachment, attachment] }]))
        .toThrow(BadRequestException);
      expect(() => service.replaceMessages(session.id, [{ kind: 'user', attachments: [{ ...attachment, id: '../bad' }] }]))
        .toThrow(BadRequestException);
    });

    it('replaceMessages() called again fully replaces the previous set, not appends (TodoWrite live-update dogfood fix relies on this)', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      service.replaceMessages(session.id, [
        { kind: 'tool', tool: 'TodoWrite', input: { todos: [{ content: 'x', status: 'pending' }] } },
      ]);
      service.replaceMessages(session.id, [
        { kind: 'tool', tool: 'TodoWrite', input: { todos: [{ content: 'x', status: 'completed' }] } },
      ]);

      const rows = service.getMessages(session.id);
      expect(rows).toHaveLength(1);
      expect(rows[0].input).toEqual({ todos: [{ content: 'x', status: 'completed' }] });
    });

    it('preserves attachment metadata omitted by an older client by transcript order', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-attachments-legacy', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ek.txt', kind: 'text' as const,
        mime: 'text/plain', size: 4 };
      service.replaceMessages(session.id, [{ kind: 'user', text: 'ilk tur', attachments: [attachment] }]);

      // The v1 client rewrites its full transcript without attachment fields when a new turn arrives.
      service.replaceMessages(session.id, [
        { kind: 'user', text: 'ilk tur' },
        { kind: 'user', text: 'yeni tur' },
      ]);

      expect(service.getMessages(session.id).map((message) => message.attachments)).toEqual([[attachment], undefined]);
      expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
    });

    it('does not inherit omitted metadata when a different message takes the same order slot', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-attachments-shifted', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ek.txt', kind: 'text' as const,
        mime: 'text/plain', size: 4 };
      service.replaceMessages(session.id, [{ kind: 'user', text: 'eski soru', attachments: [attachment] }]);

      service.replaceMessages(session.id, [{ kind: 'user', text: 'farklı soru' }]);

      expect(service.getMessages(session.id)[0].attachments).toBeUndefined();
      expect(db.select().from(chatAttachmentReleaseQueue).all().map(({ id }) => id)).toEqual([attachment.id]);
    });

    it.each<[string, ChatMessageAttachment[] | null]>([
      ['an empty array', []],
      ['null', null],
    ])('explicit %s clears attachment metadata and queues the old file', (_label, attachments) => {
      const createdAt = new Date('2026-10-03T00:00:00.000Z');
      jest.useFakeTimers().setSystemTime(createdAt);
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-attachments-clear', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ek.txt', kind: 'text' as const,
        mime: 'text/plain', size: 4 };
      service.replaceMessages(session.id, [{ kind: 'user', text: 'soru', attachments: [attachment] }]);

      service.replaceMessages(session.id, [{ kind: 'user', text: 'soru', attachments }]);

      expect(service.getMessages(session.id)[0].attachments).toEqual(attachments === null ? undefined : []);
      expect(service.releaseDueAttachments(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS))).toEqual([attachment.id]);
      jest.useRealTimers();
    });

    it('queues attachments from messages removed by a full transcript replacement', () => {
      const createdAt = new Date('2026-10-03T00:00:00.000Z');
      jest.useFakeTimers().setSystemTime(createdAt);
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-attachments-removed', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ek.txt', kind: 'text' as const,
        mime: 'text/plain', size: 4 };
      service.replaceMessages(session.id, [{ kind: 'user', attachments: [attachment] }]);

      service.replaceMessages(session.id, []);

      expect(service.releaseDueAttachments(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS))).toEqual([attachment.id]);
      jest.useRealTimers();
    });

    it('replaceMessages() with an empty array clears all messages for that session', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      service.replaceMessages(session.id, [{ kind: 'user', text: 'merhaba' }]);
      service.replaceMessages(session.id, []);
      expect(service.getMessages(session.id)).toEqual([]);
    });

    it("doesn't leak messages across sessions", () => {
      const a = service.create({ brand: 'claude', cli_session_id: 'sess-a', title: 'A' });
      const b = service.create({ brand: 'claude', cli_session_id: 'sess-b', title: 'B' });
      service.replaceMessages(a.id, [{ kind: 'user', text: 'a mesajı' }]);
      service.replaceMessages(b.id, [{ kind: 'user', text: 'b mesajı' }]);

      expect(service.getMessages(a.id)).toHaveLength(1);
      expect(service.getMessages(a.id)[0].text).toBe('a mesajı');
      expect(service.getMessages(b.id)[0].text).toBe('b mesajı');
    });

    it("remove() also deletes that session's messages (no orphan rows)", () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-1', title: 'X' });
      service.replaceMessages(session.id, [{ kind: 'user', text: 'merhaba' }]);

      service.remove(session.id);

      // Direct table check, not just "getMessages now 404s" (that's true
      // regardless of whether the rows were actually cleaned up) - this
      // schema has no DB-level FK/cascade (see chatMessages' doc), so this
      // is the one thing actually proving ChatService.remove() does it
      // itself.
      const leftover = db
        .select()
        .from(chatMessages)
        .where(eq(chatMessages.chat_session_id, session.id))
        .all();
      expect(leftover).toEqual([]);
    });

    it('releaseDueAttachments() drops a queued id still shared by a saved fork', () => {
      const parent = service.create({ brand: 'claude', cli_session_id: 'parent', title: 'Ana' });
      const fork = service.create({ brand: 'claude', cli_session_id: 'fork', title: 'Dal', parent_session_id: parent.id });
      const shared = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ortak.txt', kind: 'text' as const,
        mime: 'text/plain', size: 10 };
      const parentOnly = { ...shared, id: '1123456789abcdefghijklmnopqrstuv', name: 'ana.txt' };
      service.replaceMessages(parent.id, [{ kind: 'user', attachments: [shared, parentOnly] }]);
      service.replaceMessages(fork.id, [{ kind: 'user', attachments: [shared] }]);

      const now = new Date(Date.now() + ATTACHMENT_RELEASE_DELAY_MS);
      service.remove(parent.id);
      const parentRelease = service.releaseDueAttachments(now);
      expect(parentRelease).toEqual([parentOnly.id]);
      service.acknowledgeReleasedAttachments(parentRelease);
      expect(service.getMessages(fork.id)[0].attachments).toEqual([shared]);
      service.remove(fork.id);
      expect(service.releaseDueAttachments(new Date(now.getTime() + ATTACHMENT_RELEASE_DELAY_MS))).toEqual([shared.id]);
    });

    it('releaseDueAttachments() rechecks references when a fork is saved after the parent was deleted', () => {
      const parent = service.create({ brand: 'claude', cli_session_id: 'parent-late', title: 'Ana' });
      const fork = service.create({ brand: 'claude', cli_session_id: 'fork-late', title: 'Dal', parent_session_id: parent.id });
      const shared = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ortak.txt', kind: 'text' as const,
        mime: 'text/plain', size: 10 };
      const createdAt = new Date('2026-10-03T00:00:00.000Z');
      jest.useFakeTimers().setSystemTime(createdAt);
      service.replaceMessages(parent.id, [{ kind: 'user', attachments: [shared] }]);
      service.remove(parent.id);

      jest.setSystemTime(new Date(createdAt.getTime() + 30 * 60 * 1000));
      service.replaceMessages(fork.id, [{ kind: 'user', attachments: [shared] }]);
      jest.setSystemTime(new Date(createdAt.getTime() + ATTACHMENT_RELEASE_DELAY_MS));

      expect(service.releaseDueAttachments()).toEqual([]);
      expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
      jest.useRealTimers();
    });

    it('acknowledgeReleasedAttachments() removes the successfully released ids', () => {
      const session = service.create({ brand: 'claude', cli_session_id: 'sess-ack', title: 'X' });
      const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'a.txt', kind: 'text' as const,
        mime: 'text/plain', size: 1 };
      service.replaceMessages(session.id, [{ kind: 'user', attachments: [attachment] }]);
      service.remove(session.id);

      const due = service.releaseDueAttachments(new Date(Date.now() + ATTACHMENT_RELEASE_DELAY_MS));
      expect(due).toEqual([attachment.id]);
      service.acknowledgeReleasedAttachments(due);
      expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
      expect(service.releaseDueAttachments(new Date(Date.now() + 2 * ATTACHMENT_RELEASE_DELAY_MS))).toEqual([]);
    });
  });
});

// SQLite refuses a statement with more than 32,766 bound variables, so every
// statement whose size follows the input has to be split.
describe('ChatService writes larger than one SQL statement can bind', () => {
  const VARIABLE_BUDGET = 900;
  // 13 bound columns per message row: floor(900 / 13).
  const MESSAGE_CHUNK = 69;
  let db: DrizzleDb;
  let service: ChatService;
  let events: EventsService;

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    service = new ChatService(db, events);
  });
  afterEach(() => {
    jest.restoreAllMocks();
    db.$client.close();
  });

  const newSession = (label: string) => service.create({ brand: 'claude', cli_session_id: `sess-${label}`, title: label });
  const makeItems = (count: number, label = 'mesaj'): ChatMessageItem[] => Array.from({ length: count }, (_, index) => (
    index % 2 === 0
      ? { id: `${label}-${index}`, kind: 'user', text: `${label} ${index}`, tool: null, input: undefined, output: null,
        is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }
      : { id: `${label}-${index}`, kind: 'tool', text: null, tool: 'Bash', input: { command: `echo ${index}` }, output: `çıktı ${index}`,
        is_error: index % 3 === 0, cost_usd: index / 1000, input_tokens: index, output_tokens: index * 2 }
  ));
  const attachmentIds = (count: number) => Array.from({ length: count }, (_, index) => String(index).padStart(32, '0'));
  // Ten attachments per message, the most one message may carry.
  const itemsWithAttachments = (ids: string[]): ChatMessageItem[] => Array.from({ length: Math.ceil(ids.length / 10) }, (_, index) => ({
    kind: 'user', text: `ekli ${index}`,
    attachments: ids.slice(index * 10, index * 10 + 10)
      .map((id) => ({ id, name: 'ek.txt', kind: 'text' as const, mime: 'text/plain', size: 4 })),
  }));
  const queuedIds = () => db.select({ id: chatAttachmentReleaseQueue.id }).from(chatAttachmentReleaseQueue)
    .orderBy(chatAttachmentReleaseQueue.id).all().map(({ id }) => id);
  const storedSeqs = (sessionId: number) => db.select({ id: chatMessages.id, seq: chatMessages.seq }).from(chatMessages)
    .where(eq(chatMessages.chat_session_id, sessionId)).orderBy(chatMessages.id).all();
  // The number of variables each matching statement binds.
  const spyOnVariables = (pattern: RegExp) => {
    const prepare = jest.spyOn(db.$client, 'prepare');
    return () => prepare.mock.calls.map(([statement]) => statement).filter((statement) => pattern.test(statement))
      .map((statement) => statement.split('?').length - 1);
  };

  it('saves a 5,000-item conversation and reads it back unchanged', () => {
    const session = newSession('long');
    const items = makeItems(5_000);

    const startedAt = performance.now();
    const head = service.replaceMessages(session.id, items);
    const elapsed = performance.now() - startedAt;
    console.log(`replaceMessages: 5000 items in ${elapsed.toFixed(1)} ms`);

    expect(service.getMessages(session.id)).toEqual(items);
    const stored = storedSeqs(session.id);
    // Insert order is transcript order, across statements too.
    expect(stored.map(({ seq }) => seq)).toEqual(items.map((_, index) => index));
    expect(head).toEqual({ count: 5_000, last_id: stored.at(-1)?.id });
  });

  it('patchMessages() replaces a 5,000-item tail, keeps the head rows and records one event', () => {
    const session = newSession('long-tail');
    const first = makeItems(3, 'ilk');
    const head = service.replaceMessages(session.id, first);
    const keptRows = storedSeqs(session.id).slice(0, 2);
    const tail = makeItems(5_000, 'yeni');
    const record = jest.spyOn(events, 'record');

    const next = service.patchMessages(session.id, {
      from_seq: 2, expected_count: head.count, expected_last_id: head.last_id, items: tail,
    });

    expect(service.getMessages(session.id)).toEqual([...first.slice(0, 2), ...tail]);
    expect(storedSeqs(session.id).slice(0, 2)).toEqual(keptRows);
    expect(next).toEqual({ count: 5_002, last_id: storedSeqs(session.id).at(-1)?.id });
    expect(record).toHaveBeenCalledTimes(1);
  });

  it.each([
    [0, []],
    [1, [1]],
    [MESSAGE_CHUNK - 1, [MESSAGE_CHUNK - 1]],
    [MESSAGE_CHUNK, [MESSAGE_CHUNK]],
    [MESSAGE_CHUNK + 1, [MESSAGE_CHUNK, 1]],
    [MESSAGE_CHUNK * 2, [MESSAGE_CHUNK, MESSAGE_CHUNK]],
    [MESSAGE_CHUNK * 2 + 1, [MESSAGE_CHUNK, MESSAGE_CHUNK, 1]],
  ])('writes %i items in statements of %j rows', (count, rowsPerStatement) => {
    const session = newSession(`edge-${count}`);
    service.replaceMessages(session.id, makeItems(2, 'eski'));
    const items = makeItems(count);
    const variables = spyOnVariables(/^insert into "chat_messages"/);

    const head = service.replaceMessages(session.id, items);

    expect(variables()).toEqual(rowsPerStatement.map((rows) => rows * 13));
    expect(Math.max(0, ...variables())).toBeLessThanOrEqual(VARIABLE_BUDGET);
    expect(head.count).toBe(count);
    expect(service.getMessages(session.id)).toEqual(items);
  });

  it('keeps the old transcript whole when a later statement fails', () => {
    const session = newSession('rollback');
    const oldIds = attachmentIds(1);
    service.replaceMessages(session.id, itemsWithAttachments(oldIds));
    const before = { rows: storedSeqs(session.id), messages: service.getMessages(session.id) };
    const items = makeItems(MESSAGE_CHUNK * 2 + 1);
    // Only the last row, alone in the third statement, breaks the NOT NULL rule.
    items[items.length - 1] = { kind: null as unknown as string };
    const variables = spyOnVariables(/^insert into "chat_messages"/);
    const record = jest.spyOn(events, 'record');

    expect(() => service.replaceMessages(session.id, items)).toThrow(/NOT NULL/);

    expect(variables()).toHaveLength(3);
    expect({ rows: storedSeqs(session.id), messages: service.getMessages(session.id) }).toEqual(before);
    expect(queuedIds()).toEqual([]);
    expect(record).not.toHaveBeenCalled();
  });

  it('queues every attachment a rewrite or a removal drops, however many there are', () => {
    const ids = attachmentIds(17_000);
    const rewritten = newSession('rewrite');
    service.replaceMessages(rewritten.id, itemsWithAttachments(ids));
    const variables = spyOnVariables(/^insert into "chat_attachment_release_queue"/);

    service.replaceMessages(rewritten.id, []);
    expect(queuedIds()).toEqual(ids);

    db.delete(chatAttachmentReleaseQueue).run();
    const removed = newSession('remove');
    service.replaceMessages(removed.id, itemsWithAttachments(ids));
    service.remove(removed.id);
    expect(queuedIds()).toEqual(ids);
    expect(service.chatSessionExists(removed.id)).toBe(false);
    expect(Math.max(...variables())).toBeLessThanOrEqual(VARIABLE_BUDGET);
  });

  it('queueAttachmentRelease() and acknowledgeReleasedAttachments() take any number of ids', () => {
    const ids = attachmentIds(33_000);
    const variables = spyOnVariables(/"chat_attachment_release_queue"/);

    service.queueAttachmentRelease(ids);
    expect(queuedIds()).toEqual(ids);

    service.acknowledgeReleasedAttachments(ids.slice(1));
    expect(queuedIds()).toEqual(ids.slice(0, 1));
    expect(Math.max(...variables())).toBeLessThanOrEqual(VARIABLE_BUDGET);
  });

  it('acknowledgeReleasedAttachments() removes more ids than one statement can bind', () => {
    const ids = attachmentIds(33_000);
    const insert = db.$client.prepare('INSERT INTO chat_attachment_release_queue (id, queued_at) VALUES (?, 0)');
    db.$client.transaction(() => ids.forEach((id) => insert.run(id)))();

    service.acknowledgeReleasedAttachments(ids);

    expect(queuedIds()).toEqual([]);
  });
});

describe('ChatService.patchMessages (incremental save)', () => {
  let db: DrizzleDb;
  let service: ChatService;
  const attachment = { id: '0123456789abcdefghijklmnopqrstuv', name: 'ek.txt', kind: 'text' as const,
    mime: 'text/plain', size: 4 };

  beforeEach(() => {
    db = createDb(':memory:');
    service = new ChatService(db, new EventsService(db));
  });

  function newSession(label: string) {
    return service.create({ brand: 'claude', cli_session_id: `sess-${label}`, title: label });
  }
  const rowIds = (sessionId: number) => db.select({ id: chatMessages.id, seq: chatMessages.seq }).from(chatMessages)
    .where(eq(chatMessages.chat_session_id, sessionId)).orderBy(chatMessages.seq).all();
  const texts = (sessionId: number) => service.getMessages(sessionId).map((message) => message.text);
  // What a client that saved last would send as its view of the stored head.
  const headOf = (sessionId: number) => {
    const rows = rowIds(sessionId);
    return { expected_count: rows.length, expected_last_id: rows.at(-1)?.id ?? null };
  };

  it('appends without touching the rows that were already stored', () => {
    const session = newSession('append');
    service.replaceMessages(session.id, [
      { kind: 'user', text: 'bir' }, { kind: 'text', text: 'iki' }, { kind: 'user', text: 'üç' },
    ]);
    const before = rowIds(session.id);

    service.patchMessages(session.id, {
      from_seq: 3, ...headOf(session.id), items: [{ kind: 'text', text: 'dört' }, { kind: 'done' }],
    });

    expect(texts(session.id)).toEqual(['bir', 'iki', 'üç', 'dört', null]);
    // Same database ids = the old rows were never deleted and re-inserted.
    expect(rowIds(session.id).slice(0, 3)).toEqual(before);
  });

  it('rewrites only the tail when history changes, keeping the head rows', () => {
    const session = newSession('rewrite');
    service.replaceMessages(session.id, [
      { kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }, { kind: 'user', text: 'c' }, { kind: 'text', text: 'd' },
    ]);
    const before = rowIds(session.id);

    // A turn re-run from message 2: everything from there on is replaced.
    service.patchMessages(session.id, {
      from_seq: 2, ...headOf(session.id), items: [{ kind: 'user', text: 'c2' }],
    });

    expect(texts(session.id)).toEqual(['a', 'b', 'c2']);
    expect(rowIds(session.id).slice(0, 2)).toEqual(before.slice(0, 2));
  });

  it('refuses with 409 and writes nothing when the stored count is not the one the client expected', () => {
    const session = newSession('conflict');
    service.replaceMessages(session.id, [{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }]);

    expect(() => service.patchMessages(session.id, {
      from_seq: 1, ...headOf(session.id), expected_count: 5, items: [{ kind: 'text', text: 'x' }],
    })).toThrow(ConflictException);
    expect(texts(session.id)).toEqual(['a', 'b']);
  });

  it('refuses a stale client even when another writer rewrote the history at the same length', () => {
    const session = newSession('same-length');
    service.replaceMessages(session.id, [{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }]);
    const stale = headOf(session.id);

    // Another client replaces the whole history with two different messages: same count.
    service.replaceMessages(session.id, [{ kind: 'user', text: 'x' }, { kind: 'text', text: 'y' }]);

    expect(() => service.patchMessages(session.id, {
      from_seq: 2, ...stale, items: [{ kind: 'text', text: 'c' }],
    })).toThrow(ConflictException);
    expect(texts(session.id)).toEqual(['x', 'y']);
  });

  it('refuses a stale client after a tail rewrite by another PATCH, and returns the new head for chaining', () => {
    const session = newSession('chain');
    service.replaceMessages(session.id, [{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }]);
    const first = headOf(session.id);

    const afterOther = service.patchMessages(session.id, { from_seq: 1, ...first, items: [{ kind: 'text', text: 'b2' }] });
    expect({ expected_count: afterOther.count, expected_last_id: afterOther.last_id }).toEqual(headOf(session.id));
    expect(afterOther.last_id).not.toBe(first.expected_last_id);

    expect(() => service.patchMessages(session.id, {
      from_seq: 2, ...first, items: [{ kind: 'text', text: 'late' }],
    })).toThrow(ConflictException);
    // The chain continues from the head the last write returned.
    const next = service.patchMessages(session.id, {
      from_seq: 2, expected_count: afterOther.count, expected_last_id: afterOther.last_id,
      items: [{ kind: 'text', text: 'c' }],
    });
    expect(next.count).toBe(3);
    expect(texts(session.id)).toEqual(['a', 'b2', 'c']);
  });

  it('starts an empty chat with a null last id, and rejects null for a chat that has rows', () => {
    const session = newSession('empty');
    const created = service.patchMessages(session.id, {
      from_seq: 0, expected_count: 0, expected_last_id: null, items: [{ kind: 'user', text: 'a' }],
    });
    expect(created.count).toBe(1);

    expect(() => service.patchMessages(session.id, {
      from_seq: 1, expected_count: 1, expected_last_id: null, items: [],
    })).toThrow(BadRequestException);
  });

  it('does not leave a half-written tail when the batch fails validation', () => {
    const session = newSession('atomic');
    service.replaceMessages(session.id, [{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }]);

    expect(() => service.patchMessages(session.id, {
      from_seq: 1, ...headOf(session.id),
      items: [{ kind: 'text', text: 'ok' }, { kind: 'user', attachments: [{ ...attachment, id: '../bad' }] }],
    })).toThrow(BadRequestException);

    expect(texts(session.id)).toEqual(['a', 'b']);
  });

  it.each([
    ['a negative from_seq', { from_seq: -1, items: [] }],
    ['a fractional from_seq', { from_seq: 0.5, items: [] }],
    ['a from_seq beyond expected_count', { from_seq: 3, items: [] }],
    ['a missing expected_count', { from_seq: 0, expected_count: undefined, items: [] }],
    ['a missing expected_last_id', { from_seq: 0, expected_last_id: undefined, items: [] }],
    ['a zero last id', { from_seq: 0, expected_last_id: 0, items: [] }],
    ['items that are not an array', { from_seq: 0, items: 'x' }],
  ])('rejects %s', (_label, overrides) => {
    const session = newSession('invalid');
    service.replaceMessages(session.id, [{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }]);

    expect(() => service.patchMessages(session.id, { ...headOf(session.id), ...overrides } as never)).toThrow(BadRequestException);
    expect(texts(session.id)).toEqual(['a', 'b']);
  });

  it('throws NotFoundException for an unknown session', () => {
    expect(() => service.patchMessages(999, { from_seq: 0, expected_count: 0, expected_last_id: null, items: [] })).toThrow(NotFoundException);
  });

  it('keeps an attachment that the untouched head still references when the tail drops it', () => {
    const session = newSession('attach-head');
    service.replaceMessages(session.id, [
      { kind: 'user', text: 'soru', attachments: [attachment] },
      { kind: 'user', text: 'tekrar', attachments: [attachment] },
    ]);

    service.patchMessages(session.id, { from_seq: 1, ...headOf(session.id), items: [{ kind: 'user', text: 'tekrar', attachments: [] }] });

    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
    expect(service.getMessages(session.id)[0].attachments).toEqual([attachment]);
  });

  it('queues an attachment that only the replaced tail referenced', () => {
    const session = newSession('attach-tail');
    service.replaceMessages(session.id, [
      { kind: 'user', text: 'soru' },
      { kind: 'user', text: 'ekli', attachments: [attachment] },
    ]);

    service.patchMessages(session.id, { from_seq: 1, ...headOf(session.id), items: [{ kind: 'user', text: 'ekli', attachments: [] }] });

    expect(db.select().from(chatAttachmentReleaseQueue).all().map(({ id }) => id)).toEqual([attachment.id]);
  });

  it('inherits omitted attachment metadata inside the rewritten tail, as a full replace does', () => {
    const session = newSession('attach-inherit');
    service.replaceMessages(session.id, [
      { kind: 'user', text: 'ilk' },
      { kind: 'user', text: 'ekli soru', attachments: [attachment] },
    ]);

    service.patchMessages(session.id, {
      from_seq: 1, ...headOf(session.id), items: [{ kind: 'user', text: 'ekli soru' }, { kind: 'text', text: 'cevap' }],
    });

    expect(service.getMessages(session.id).map((message) => message.attachments)).toEqual([undefined, [attachment], undefined]);
    expect(db.select().from(chatAttachmentReleaseQueue).all()).toEqual([]);
  });

  it('a long conversation is saved with a body that does not grow with its length', () => {
    const session = newSession('long');
    const first = Array.from({ length: 500 }, (_, index) => ({ kind: 'text', text: `satır ${index} ${'x'.repeat(200)}` }));
    service.replaceMessages(session.id, first);

    const body = { from_seq: 500, ...headOf(session.id), items: [{ kind: 'text', text: 'yeni' }] };
    service.patchMessages(session.id, body);

    expect(JSON.stringify(body).length).toBeLessThan(200);
    expect(service.getMessages(session.id)).toHaveLength(501);
  });
});
