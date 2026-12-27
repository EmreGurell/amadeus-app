import { BadRequestException, ConflictException } from '@nestjs/common';
import Database from 'better-sqlite3';
import { eq } from 'drizzle-orm';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { createDb, type DrizzleDb } from '../db/client';
import { chatMessages } from '../db/schema';
import { EventsService } from '../events/events.service';
import { ChatService } from './chat.service';
import { ChatController } from './chat.controller';

describe('chat message identity contract', () => {
  let db: DrizzleDb;
  let service: ChatService;

  beforeEach(() => {
    db = createDb(':memory:');
    service = new ChatService(db, new EventsService(db));
  });
  afterEach(() => db.$client.close());

  it('round-trips stable message ids through PUT and PATCH despite changing database ids', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'identity', title: 'Identity' });
    const original = { id: 'client-tool', kind: 'tool', text: 'before' };
    const head = service.replaceMessages(session.id, [original]);
    expect(service.getMessages(session.id)[0]).toMatchObject(original);
    const next = service.patchMessages(session.id, {
      from_seq: 0, expected_count: head.count, expected_last_id: head.last_id,
      items: [{ ...original, text: 'after' }],
    });
    expect(next.last_id).not.toBe(head.last_id);
    expect(service.getMessages(session.id)[0]).toMatchObject({ ...original, text: 'after' });
  });

  it('gives legacy messages repeatable identities and keeps them when resaved', () => {
    const session = service.create({ brand: 'codex', cli_session_id: 'legacy', title: 'Legacy' });
    service.replaceMessages(session.id, [{ kind: 'user', text: 'legacy message' }]);
    const first = service.getMessages(session.id);
    expect(first[0]).toHaveProperty('id', `stored:${session.id}:1`);
    expect(service.getMessages(session.id)).toEqual(first);
    service.replaceMessages(session.id, first);
    expect(service.getMessages(session.id)).toEqual(first);
  });

  it.each(['PUT', 'PATCH'])('inherits stable ids only for unchanged legacy slots on %s', (method) => {
    const session = service.create({ brand: 'codex', cli_session_id: 'legacy-write', title: 'Legacy write' });
    const prefix = { id: 'prefix', kind: 'user', text: 'prefix' };
    const head = service.replaceMessages(session.id, [
      prefix,
      { id: 'unchanged-tool', kind: 'tool', text: 'same', output: 'before' },
      { id: 'old-explicit', kind: 'text', text: 'explicit' },
      { id: 'old-text', kind: 'text', text: 'before' },
      { id: 'old-kind', kind: 'text', text: 'same text' },
    ]);
    const tail = [
      { kind: 'tool', text: 'same', output: 'after' },
      { id: 'new-explicit', kind: 'text', text: 'explicit' },
      { kind: 'text', text: 'after' },
      { kind: 'user', text: 'same text' },
      { kind: 'text', text: 'new message' },
    ];
    if (method === 'PUT') {
      service.replaceMessages(session.id, [{ kind: prefix.kind, text: prefix.text }, ...tail]);
    } else {
      service.patchMessages(session.id, {
        from_seq: 1, expected_count: head.count, expected_last_id: head.last_id, items: tail,
      });
    }

    const rows = db.select().from(chatMessages)
      .where(eq(chatMessages.chat_session_id, session.id)).all().sort((left, right) => left.seq - right.seq);
    expect(rows.map((row) => row.stable_id)).toEqual([
      'prefix', 'unchanged-tool', 'new-explicit', null, null, null,
    ]);
    expect(service.getMessages(session.id).map((item) => item.id)).toEqual([
      'prefix', 'unchanged-tool', 'new-explicit', ...rows.slice(3).map((row) => `stored:${session.id}:${row.id}`),
    ]);
    expect(service.getMessages(session.id)[1]?.output).toBe('after');
  });

  it('returns the head of its own write even if another writer runs after commit', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'race', title: 'Race' });
    const events = new EventsService(db);
    service = new ChatService(db, events);
    let raced = false;
    const record = events.record.bind(events);
    jest.spyOn(events, 'record').mockImplementation((...args) => {
      if (!raced) {
        raced = true;
        service.replaceMessages(session.id, [{ id: 'remote', kind: 'text', text: 'remote' }]);
      }
      return record(...args);
    });
    const ownHead = service.replaceMessages(session.id, [{ id: 'local', kind: 'text', text: 'local' }]);
    const current = db.select().from(chatMessages).where(eq(chatMessages.chat_session_id, session.id)).get()!;
    expect(ownHead).toEqual({ count: 1, last_id: current.id - 1 });
    expect(current.stable_id).toBe('remote');
  });

  it('returns a snapshot head usable for guarded writes and rejects a stale head without changing rows', () => {
    const session = service.create({ brand: 'claude', cli_session_id: 'snapshot', title: 'Snapshot' });
    const controller = new ChatController(service);
    expect(controller.getMessagesSnapshot(String(session.id))).toEqual({ count: 0, last_id: null, items: [] });
    const base = { id: 'base', kind: 'user', text: 'base' };
    service.replaceMessages(session.id, [base]);
    const snapshot = controller.getMessagesSnapshot(String(session.id));
    expect(snapshot.items).toEqual(service.getMessages(session.id));
    expect(snapshot.count).toBe(snapshot.items.length);
    expect(snapshot.last_id).toBe(db.select().from(chatMessages).get()!.id);
    service.patchMessages(session.id, {
      from_seq: snapshot.count, expected_count: snapshot.count, expected_last_id: snapshot.last_id,
      items: [{ id: 'remote', kind: 'text', text: 'remote' }],
    });
    const before = controller.getMessagesSnapshot(String(session.id));
    expect(() => service.patchMessages(session.id, {
      from_seq: snapshot.count, expected_count: snapshot.count, expected_last_id: snapshot.last_id,
      items: [{ id: 'local', kind: 'text', text: 'local' }],
    })).toThrow(ConflictException);
    expect(controller.getMessagesSnapshot(String(session.id))).toEqual(before);
    expect(before.items.map((item) => item.id)).toEqual(['base', 'remote']);
    expect(() => controller.getMessagesSnapshot('invalid')).toThrow(BadRequestException);
  });

  it('migration 0048 preserves legacy data without requiring a client id', () => {
    const sqlite = new Database(':memory:');
    try {
      sqlite.exec("CREATE TABLE chat_messages (id INTEGER PRIMARY KEY, text TEXT); INSERT INTO chat_messages VALUES (1, 'legacy');");
      sqlite.exec(readFileSync(resolve(__dirname, '../../drizzle/0048_chat_message_stable_id.sql'), 'utf8'));
      expect(sqlite.prepare('SELECT * FROM chat_messages').get()).toEqual({ id: 1, text: 'legacy', stable_id: null });
    } finally { sqlite.close(); }
  });

  it.each(['', 123, 'x'.repeat(201)])('rejects an invalid supplied message id before replacing rows: %s', (id) => {
    const session = service.create({ brand: 'claude', cli_session_id: 'invalid', title: 'Invalid' });
    service.replaceMessages(session.id, [{ id: 'base', kind: 'user', text: 'base' }]);
    const before = service.getMessagesSnapshot(session.id);
    expect(() => service.replaceMessages(session.id, [{ id: id as string, kind: 'user' }])).toThrow(BadRequestException);
    expect(service.getMessagesSnapshot(session.id)).toEqual(before);
  });
});
