import { createDb, type DrizzleDb } from '../db/client';
import {
  EventsService,
  MAX_ROWS,
  RETENTION_MS,
  type ChangeEventView,
} from './events.service';

describe('EventsService', () => {
  let db: DrizzleDb;
  let service: EventsService;
  const t0 = new Date('2026-09-17T10:00:00.000Z');

  beforeEach(() => {
    db = createDb(':memory:');
    service = new EventsService(db);
  });

  it('records in order and replays everything after a cursor', () => {
    service.record('agents', 'hera', 'created', t0);
    service.record('skills', 'browse', 'updated', t0);
    service.record('agents', 'hera', 'deleted', t0);

    const all = service.since(0);
    expect(all.events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['agents', 'hera', 'created'],
      ['skills', 'browse', 'updated'],
      ['agents', 'hera', 'deleted'],
    ]);
    expect(all.cursor).toBe(all.events[2].id);
    expect(all.reset).toBe(false);

    const rest = service.since(all.events[0].id);
    expect(rest.events).toHaveLength(2);
    expect(rest.events[0].collection).toBe('skills');
  });

  it('an empty tail keeps the caller cursor instead of rewinding it', () => {
    service.record('tasks', '1', 'created', t0);
    const first = service.since(0);
    const again = service.since(first.cursor);
    expect(again.events).toHaveLength(0);
    expect(again.cursor).toBe(first.cursor);
  });

  it('head is the newest id, and 0 on an empty log', () => {
    expect(service.head()).toBe(0);
    service.record('rules', '7', 'updated', t0);
    expect(service.head()).toBe(service.since(0).events[0].id);
  });

  it('notifies live listeners and stops after unsubscribe', () => {
    const seen: ChangeEventView[] = [];
    const unsubscribe = service.subscribe((event) => seen.push(event));
    service.record('accounts', 'claude-1', 'updated', t0);
    expect(seen).toHaveLength(1);
    expect(seen[0]).toMatchObject({
      collection: 'accounts',
      entity_id: 'claude-1',
      kind: 'updated',
    });

    unsubscribe();
    service.record('accounts', 'claude-1', 'deleted', t0);
    expect(seen).toHaveLength(1);
    expect(service.listenerCount()).toBe(0);
  });

  it('one throwing listener does not stop the others or the write', () => {
    const seen: number[] = [];
    service.subscribe(() => {
      throw new Error('boom');
    });
    service.subscribe((event) => seen.push(event.id));
    expect(() => service.record('agents', 'hera', 'created', t0)).not.toThrow();
    expect(seen).toHaveLength(1);
    expect(service.since(0).events).toHaveLength(1);
  });

  it('reports a gap when the cursor predates what is retained', () => {
    for (let i = 0; i < 3; i += 1) {
      service.record('tasks', String(i), 'created', t0);
    }
    const before = service.since(0);
    const oldest = before.events[0].id;
    // Simulate retention having dropped the first two events.
    service.prune(new Date(t0.getTime() + RETENTION_MS + 1000));
    service.record('tasks', 'fresh', 'created', t0);

    expect(service.hasGap(oldest)).toBe(true);
    expect(service.since(oldest).reset).toBe(true);
    // A client that is up to date sees no gap.
    expect(service.since(service.head()).reset).toBe(false);
  });

  it('cursor 0 is not a gap on an empty log', () => {
    expect(service.hasGap(0)).toBe(false);
    expect(service.since(0).reset).toBe(false);
  });

  it('a cursor ahead of the newest event is a gap - it came from another database', () => {
    // A restored backup or a replaced dashboard.db: the client holds an id
    // this log has never issued, so "nothing newer than yours" would be a
    // lie and it must refetch.
    expect(service.hasGap(7)).toBe(true);
    service.record('agents', 'hera', 'created', t0);
    expect(service.hasGap(service.head())).toBe(false);
    expect(service.hasGap(service.head() + 1)).toBe(true);
    expect(service.since(service.head() + 1).reset).toBe(true);
  });

  it('prune drops events past the retention window', () => {
    service.record('tasks', 'old', 'created', t0);
    const later = new Date(t0.getTime() + RETENTION_MS + 1000);
    service.record('tasks', 'new', 'created', later);

    expect(service.prune(later)).toBe(1);
    const left = service.since(0);
    expect(left.events).toHaveLength(1);
    expect(left.events[0].entity_id).toBe('new');
  });

  it('prune trims the log down to MAX_ROWS and ids keep moving forward', () => {
    const rows = MAX_ROWS + 50;
    for (let i = 0; i < rows; i += 1) {
      service.record('tasks', String(i), 'created', t0);
    }
    // record prunes on its own every PRUNE_EVERY writes; force the exact
    // boundary here so the assertion does not depend on that cadence.
    service.prune(t0);
    // Ids are contiguous, so oldest..head is the retained count - cheaper to
    // assert than paging through MAX_ROWS rows (since() caps a page well
    // below that).
    const oldest = service.since(0, 1).events[0];
    expect(service.head() - oldest.id + 1).toBe(MAX_ROWS);
    expect(oldest.entity_id).toBe(String(rows - MAX_ROWS));

    // AUTOINCREMENT: an id is never reused after the prefix is deleted, so a
    // cursor a client is holding can never suddenly point at a newer row.
    const headBefore = service.head();
    service.record('tasks', 'after-prune', 'created', t0);
    expect(service.head()).toBe(headBefore + 1);
  });
});
