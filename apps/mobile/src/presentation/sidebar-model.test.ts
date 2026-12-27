import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatSessionSummary } from '../domain/entities.ts';
import { filterSidebar, groupSidebar, snippetParts } from './sidebar-model.ts';

const session = (id: number, createdAt: string, chatProjectId: number | null, title = `Sohbet ${id}`): ChatSessionSummary =>
  ({ id, title, createdAt, chatProjectId, parentSessionId: null });

test('groups sessions under their project and keeps the rest loose, newest first', () => {
  const groups = groupSidebar(
    [session(1, '2026-10-01T00:00:00Z', null), session(2, '2026-10-03T00:00:00Z', 5),
      session(3, '2026-10-02T00:00:00Z', 5), session(4, '2026-10-04T00:00:00Z', 99)],
    [{ id: 5, name: 'Amadeus' }, { id: 6, name: 'Boş' }],
  );
  assert.deepEqual(groups.projects.map((group) => [group.project.id, group.sessions.map((s) => s.id)]), [[5, [2, 3]], [6, []]]);
  assert.deepEqual(groups.loose.map((s) => s.id), [4, 1]);
});

const sample = () => groupSidebar(
  [session(1, '2026-10-01T00:00:00Z', null, 'Işık hızı'), session(2, '2026-10-03T00:00:00Z', 5, 'Plan'),
    session(3, '2026-10-02T00:00:00Z', 5, 'Tasarım notları')],
  [{ id: 5, name: 'Amadeus' }, { id: 6, name: 'Boş' }],
);

test('an empty query leaves the drawer untouched', () => {
  const groups = sample();
  assert.equal(filterSidebar(groups, '   '), groups);
});

test('search matches chat titles case-insensitively with Turkish casing', () => {
  const result = filterSidebar(sample(), 'IŞIK');
  assert.deepEqual(result.loose.map((s) => s.id), [1]);
  assert.deepEqual(result.projects, []);
});

test('a matching project keeps all its chats, a matching chat keeps only itself', () => {
  assert.deepEqual(filterSidebar(sample(), 'amadeus').projects.map((g) => [g.project.id, g.sessions.length]), [[5, 2]]);
  assert.deepEqual(filterSidebar(sample(), 'tasarım').projects.map((g) => [g.project.id, g.sessions.map((s) => s.id)]), [[5, [3]]]);
});

test('snippetParts splits around the match and ignores a range outside the snippet', () => {
  assert.deepEqual(snippetParts('bir deneme metni', 4, 6), { before: 'bir ', match: 'deneme', after: ' metni' });
  assert.deepEqual(snippetParts('kısa', 2, 9), { before: 'kısa', match: '', after: '' });
  assert.deepEqual(snippetParts('kısa', 0, 0), { before: 'kısa', match: '', after: '' });
});

test('orders by the last activity, falls back to creation, and settles equal times by id', () => {
  const stamped = (id: number, createdAt: string, lastActivityAt?: string | null): ChatSessionSummary =>
    ({ ...session(id, createdAt, null), ...(lastActivityAt !== undefined ? { lastActivityAt } : {}) });
  const groups = groupSidebar(
    [stamped(1, '2026-12-01T00:00:00Z', '2026-12-13T00:00:00Z'), stamped(2, '2026-12-10T00:00:00Z'), stamped(3, '2026-12-05T00:00:00Z', null),
      stamped(4, '2026-12-02T00:00:00Z', '2026-12-10T00:00:00Z')],
    [],
  );
  assert.deepEqual(groups.loose.map((s) => s.id), [1, 4, 2, 3]);
});
