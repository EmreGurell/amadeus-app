import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { toChatRows } from './chat-view-model.ts';

// Desktop apps/dashboard-v2/tests/tool-group-fold.test.tsx: thinking and tools share a group; two TOOLS are required,
// a group starts open while running / failed / thinking and the reader's toggle wins afterwards.

const item = (id: string, kind: TranscriptItem['kind'], extra: Partial<TranscriptItem> = {}): TranscriptItem => ({ id, kind, ...extra });
const tool = (id: string, extra: Partial<TranscriptItem> = {}) =>
  item(id, 'tool', { tool: 'Read', completed: true, output: 'ok', ...extra });
const think = (id: string, extra: Partial<TranscriptItem> = {}) => item(id, 'thinking', { text: 'düşünce', ...extra });
const command = (id: string, extra: Partial<TranscriptItem> = {}) =>
  item(id, 'tool', { tool: 'Bash', input: { command: `echo ${id}` }, completed: true, code: '0', ...extra });
const text = (id: string) => item(id, 'text', { text: 'sonra' });

function groupOf(items: TranscriptItem[], active: boolean) {
  const row = toChatRows(items, active)[0]!;
  assert.ok(row.kind === 'tools');
  return row;
}

test('thinking between tools joins their group in order, and the group needs two tools', () => {
  const group = groupOf([tool('a'), think('t'), tool('b')], false);
  assert.equal(toChatRows([tool('a'), think('t'), tool('b')], false).length, 1);
  assert.deepEqual(group.parts.map((part) => [part.kind, part.key]), [['tool', 'a'], ['thinking', 't'], ['tool', 'b']]);
  assert.equal(group.entries.length, 2);
  assert.equal(group.label, '2 araç tamamlandı');
  // One tool plus thinking is not a group: both stay separate rows, in order.
  assert.deepEqual(toChatRows([think('t'), tool('a')], false).map((r) => r.kind), ['thinking', 'tool']);
  assert.deepEqual(toChatRows([tool('a'), think('t'), text('x')], false).map((r) => r.kind), ['tool', 'thinking', 'text']);
  // Leading thinking belongs to the run when two tools follow.
  assert.deepEqual(groupOf([think('t'), tool('a'), tool('b')], false).parts.map((part) => part.kind), ['thinking', 'tool', 'tool']);
  // An empty thinking item draws nothing and does not split the run.
  const empty = toChatRows([tool('a'), think('t', { text: ' ' }), tool('b')], false);
  assert.equal(empty.length, 1);
  assert.ok(empty[0]!.kind === 'tools' && empty[0]!.parts.length === 2);
});

test('text between tool calls still splits groups', () => {
  assert.deepEqual(toChatRows([tool('a'), tool('b'), text('x'), tool('c'), think('t'), tool('d')], false).map((r) => r.kind),
    ['tools', 'text', 'tools']);
});

test('a group starts open while a call runs, after a failure, or while thinking streams; otherwise folded', () => {
  const open = (items: TranscriptItem[], active: boolean) => groupOf(items, active).open;
  assert.equal(open([tool('a'), tool('b')], false), false);
  assert.equal(open([tool('a'), tool('b')], true), false);
  assert.equal(open([tool('a'), tool('b', { completed: false })], true), true);
  // Unfinished in a loaded history is "stopped", not running: folded.
  assert.equal(open([tool('a'), tool('b', { completed: false })], false), false);
  assert.equal(open([tool('a'), tool('b', { isError: true })], false), true);
  assert.equal(open([command('a'), command('b', { code: '2' })], false), true);
  // An unfinished failure counts as an error (open), not as running.
  assert.equal(open([tool('a'), tool('b', { completed: false, isError: true })], true), true);
  // Streaming thinking at the very end keeps the group open; a finished turn, later text or inner thinking does not.
  assert.equal(open([tool('a'), tool('b'), think('t')], true), true);
  assert.equal(open([tool('a'), tool('b'), think('t')], false), false);
  assert.equal(open([tool('a'), tool('b'), think('t'), text('x')], true), false);
  assert.equal(open([tool('a'), think('t'), tool('b')], true), false);
});

test('a group of only commands is named komut, and finished ones read "N komut çalıştırıldı"', () => {
  const label = (items: TranscriptItem[], active = false) => groupOf(items, active).label;
  assert.equal(label([command('a'), command('b'), command('c')]), '3 komut çalıştırıldı');
  assert.equal(label([command('a'), think('t'), command('b')]), '2 komut çalıştırıldı');
  assert.equal(label([command('a'), command('b', { code: '2' })]), '2 komut · 1 hata');
  assert.equal(label([command('a'), command('b', { completed: false })], true), '1 komut tamamlandı · 1 çalışıyor');
  assert.equal(label([command('a'), tool('r')]), '2 araç tamamlandı');
});

test('group model: latest / activeDot / streaming thinking only for the newest item of a streaming turn', () => {
  const group = groupOf([tool('a'), tool('b'), think('t')], true);
  assert.ok(group.latest && group.activeDot);
  assert.deepEqual(group.parts.map((part) => part.kind === 'thinking' ? part.streaming : null), [null, null, true]);
  const inner = groupOf([tool('a'), think('t'), tool('b', { completed: false })], true);
  assert.deepEqual(inner.parts.map((part) => part.kind === 'thinking' ? part.streaming : null), [null, false, null]);
  assert.ok(inner.latest && inner.activeDot);
  const idle = groupOf([tool('a'), tool('b'), think('t')], false);
  assert.ok(!idle.latest && !idle.activeDot);
  // Latest but nothing working: no dot.
  const quiet = groupOf([tool('a'), tool('b')], true);
  assert.ok(quiet.latest && !quiet.activeDot);
  const later = groupOf([tool('a'), tool('b', { completed: false }), text('x')], true);
  assert.ok(!later.latest && !later.activeDot);
  // Standalone thinking is live only as the streaming turn's last item.
  const alone = (items: TranscriptItem[], active: boolean) => {
    const row = toChatRows(items, active)[0]!;
    assert.ok(row.kind === 'thinking');
    return row.streaming;
  };
  assert.equal(alone([think('t')], true), true);
  assert.equal(alone([think('t')], false), false);
  assert.equal(alone([think('t'), text('x')], true), false);
});
