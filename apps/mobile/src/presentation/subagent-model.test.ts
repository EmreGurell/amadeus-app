import assert from 'node:assert/strict';
import test from 'node:test';
import type { RoomMessage, RoomSummary, Subagent, SubagentEvent } from '../domain/subagents.ts';
import {
  displayTask, eventsToLines, foldedSearchesLabel, foldFinishedSearches, formatElapsed, formatRelative, groupRooms, roomRows, roomStatusLabel, roomTitle,
  splitSubagents, canStop, subagentStatus, subagentTime, toolSummary,
} from './subagent-model.ts';

function sub(overrides: Partial<Subagent> = {}): Subagent {
  return {
    agentId: 'a', sessionId: 's', task: 'Görev', state: 'working', awaitingApproval: false, activeTurnId: 't1', queuedTurnId: null,
    joinedAt: '', leftAt: null, turnStartedAt: null, lastActivityAt: null, lastMessage: '', ...overrides,
  };
}

test('status labels follow the desktop view', () => {
  assert.deepEqual(subagentStatus(sub()), { label: 'Çalışıyor', tone: 'running' });
  assert.deepEqual(subagentStatus(sub({ activeTurnId: null, queuedTurnId: 'q' })), { label: 'Başlıyor…', tone: 'running' });
  assert.deepEqual(subagentStatus(sub({ awaitingApproval: true })), { label: 'Onay bekliyor', tone: 'running' });
  assert.deepEqual(subagentStatus(sub({ state: 'done' })), { label: 'Bitti', tone: 'done' });
  assert.deepEqual(subagentStatus(sub({ state: 'failed' })), { label: 'Başarısız', tone: 'error' });
  assert.deepEqual(subagentStatus(sub({ state: 'left' })), { label: 'Ayrıldı', tone: 'muted' });
});

test('elapsed and relative time', () => {
  const now = Date.parse('2026-10-27T10:00:00Z');
  assert.equal(formatElapsed('2026-10-27T09:59:30Z', now), '30 sn');
  assert.equal(formatElapsed('2026-10-27T09:57:55Z', now), '2 dk 05 sn');
  assert.equal(formatElapsed('2026-10-27T08:30:00Z', now), '1 sa 30 dk');
  assert.equal(formatElapsed(null, now), '—');
  assert.equal(formatRelative('2026-10-27T09:59:50Z', now), 'az önce');
  assert.equal(formatRelative('2026-10-27T09:40:00Z', now), '20 dk önce');
  assert.equal(formatRelative('2026-10-27T05:00:00Z', now), '5 sa önce');
  assert.equal(formatRelative('2026-10-25T10:00:00Z', now), '2 g önce');
  assert.equal(subagentTime(sub({ turnStartedAt: '2026-10-27T09:59:00Z' }), now), '60 sn'.replace('60 sn', '1 dk 00 sn'));
  assert.equal(subagentTime(sub({ state: 'done', lastActivityAt: '2026-10-27T09:40:00Z' }), now), '20 dk önce');
  assert.equal(subagentTime(sub({ state: 'done', leftAt: '2026-10-27T09:00:00Z', lastActivityAt: '2026-10-27T09:40:00Z' }), now), '1 sa önce');
});

test('task title is the first line, clipped, with a fallback', () => {
  assert.equal(displayTask('  İlk satır\nikinci', 'Ajan'), 'İlk satır');
  assert.equal(displayTask('   ', 'Ajan'), 'Ajan');
  assert.equal(displayTask('x'.repeat(200), 'Ajan').length, 120);
});

test('active sub-agents are split from finished ones', () => {
  const { active, finished } = splitSubagents([sub({ agentId: '1' }), sub({ agentId: '2', state: 'done' }), sub({ agentId: '3', state: 'failed' })]);
  assert.deepEqual(active.map((s) => s.agentId), ['1']);
  assert.deepEqual(finished.map((s) => s.agentId), ['2', '3']);
});

test('tool input summary picks the most telling field', () => {
  assert.equal(toolSummary({ command: 'npm test\nmore' }), 'npm test');
  assert.equal(toolSummary({ file_path: '/a/b.ts', other: 1 }), '/a/b.ts');
  assert.equal(toolSummary('x'), '');
  assert.equal(toolSummary({ n: 1 }), '');
});

test('events become a short transcript', () => {
  const event = (seq: number, type: string, payload: Record<string, unknown> = {}, itemId?: string): SubagentEvent => ({ seq, type, payload, ...(itemId ? { itemId } : {}) });
  const lines = eventsToLines([
    event(5, 'tool.completed', { call_id: 'c1', is_error: true }),
    event(1, 'user.message', { content: 'Testleri çalıştır' }),
    event(2, 'assistant.message', { content: 'Başlıyorum' }),
    event(3, 'tool.called', { tool: 'Bash', call_id: 'c1', input: { command: 'npm test' } }),
    event(4, 'tool.called', { tool: 'Read', call_id: 'c2', input: { file_path: 'a.ts' } }),
    event(6, 'approval.asked', { approval_id: 'p1', tool: 'Bash', summary: 'rm -rf x' }),
    event(7, 'approval.decided', { decision: 'deny' }, 'p1'),
    event(8, 'turn.failed', { message: 'bozuldu' }),
    event(9, 'turn.completed'),
    event(10, 'something.else'),
  ]);
  assert.deepEqual(lines.map((l) => [l.kind, l.text]), [
    ['task', 'Testleri çalıştır'], ['text', 'Başlıyorum'], ['tool', 'Bash · npm test'], ['tool', 'Read · a.ts'],
    ['approval', 'Bash · rm -rf x — Reddedildi'], ['error', 'bozuldu'], ['done', 'Tur bitti'],
  ]);
  assert.equal(lines[2]?.completed, true);
  assert.equal(lines[2]?.failed, true);
  assert.equal(lines[3]?.completed, false);
  assert.equal(lines[4]?.failed, true);
});

const room = (id: string, overrides: Partial<RoomSummary> = {}): RoomSummary => ({
  id, kind: 'group', title: '', status: 'open', createdAt: '2026-10-01T00:00:00Z', participants: [],
  lastMessageBy: null, lastMessage: null, lastMessageAt: null, ...overrides,
});

test('rooms: group only, newest activity first, titles and status', () => {
  const rooms = [
    room('old', { lastMessageAt: '2026-10-02T00:00:00Z' }),
    room('sub', { kind: 'subagent', lastMessageAt: '2026-10-09T00:00:00Z' }),
    room('new', { lastMessageAt: '2026-10-05T00:00:00Z' }),
    room('quiet', { createdAt: '2026-10-03T00:00:00Z' }),
  ];
  assert.deepEqual(groupRooms(rooms).map((r) => r.id), ['new', 'quiet', 'old']);
  const names = (id: string) => id.toUpperCase();
  assert.equal(roomTitle(room('x', { title: ' Başlık ' }), names), 'Başlık');
  assert.equal(roomTitle(room('x', { participants: [{ agentId: 'a', running: false, left: false }, { agentId: 'b', running: false, left: false }] }), names), 'A, B');
  assert.equal(roomTitle(room('x'), names), 'Oda');
  assert.equal(roomStatusLabel(room('x', { status: 'closed' })), 'Kapalı');
  assert.equal(roomStatusLabel(room('x', { participants: [{ agentId: 'a', running: true, left: false }] })), 'Konuşuyor');
  assert.equal(roomStatusLabel(room('x')), 'Açık');
});

test('room rows: messages keep authors, leaves and close become notes, system rows vanish', () => {
  const msg = (seq: number, type: string, agentId = 'a', content = 'x'): RoomMessage => ({ seq, agentId, type, content, mentions: [], createdAt: '' });
  const rows = roomRows([msg(3, 'leave', 'b'), msg(1, 'invite', 'a', 'görev'), msg(2, 'message'), msg(4, 'system'), msg(5, 'room_closed')], (id) => id.toUpperCase());
  assert.deepEqual(rows.map((r) => [r.kind, r.kind === 'note' ? r.text : r.text]), [
    ['message', 'görev'], ['message', 'x'], ['note', 'B odadan ayrıldı'], ['note', 'Oda kapatıldı'],
  ]);
});

test('room rows: a sub-agent result message is shown, not dropped', () => {
  const rows = roomRows([{ seq: 1, agentId: 'a', type: 'result', content: 'Sonuç verildi\n{"ok":true}', mentions: [], createdAt: '' }], (id) => id);
  assert.deepEqual(rows.map((r) => [r.kind, r.kind === 'message' ? r.text : '']), [['message', 'Sonuç verildi\n{"ok":true}']]);
});

test('the stop action is offered only while the sub-agent works (running, queued or waiting for approval)', () => {
  assert.equal(canStop(sub(), 'room-1'), true);
  assert.equal(canStop(sub({ activeTurnId: null, queuedTurnId: 'q' }), 'room-1'), true);
  assert.equal(canStop(sub({ awaitingApproval: true }), 'room-1'), true);
  // Without the room the endpoint cannot be addressed.
  assert.equal(canStop(sub(), null), false);
  for (const state of ['done', 'failed', 'left'] as const) assert.equal(canStop(sub({ state }), 'room-1'), false);
});

// H6.3b: finished (left) search workers are counted on one line, not listed; running and failed ones stay.
test('folds only finished search workers', () => {
  const isSearch = (agentId: string) => agentId.startsWith('explore-');
  const items = [
    sub({ agentId: 'explore-1', state: 'left' }), sub({ agentId: 'explore-2', state: 'left' }), sub({ agentId: 'explore-3', state: 'working' }),
    sub({ agentId: 'explore-4', state: 'failed' }), sub({ agentId: 'coder', state: 'left' }),
  ];
  const { rest, folded } = foldFinishedSearches(items, isSearch);
  assert.deepEqual(rest.map((s) => s.agentId), ['explore-3', 'explore-4', 'coder']);
  assert.equal(folded, 2);
  assert.equal(foldedSearchesLabel(2), '2 arama');
  assert.equal(foldedSearchesLabel(1), '1 arama');
});
