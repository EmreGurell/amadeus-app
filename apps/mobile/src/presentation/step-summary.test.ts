import assert from 'node:assert/strict';
import test from 'node:test';
import type { TranscriptItem } from '@amadeus/chat-core';
import { toChatRows, type GroupPart } from './chat-view-model.ts';
import { answerEnds, runningStep, stepDetail, stepSummary, waitsQuietly } from './step-summary.ts';

const item = (id: string, kind: TranscriptItem['kind'], extra: Partial<TranscriptItem> = {}): TranscriptItem => ({ id, kind, ...extra });
const read = (id: string, extra: Partial<TranscriptItem> = {}) => item(id, 'tool', { tool: 'Read', completed: true, output: 'ok', ...extra });
const edit = (id: string, file: string, extra: Partial<TranscriptItem> = {}) => item(id, 'tool', { tool: 'Edit', input: { file_path: file }, completed: true, output: 'ok', ...extra });
const text = (id: string, words: string) => item(id, 'text', { text: words });
const user = (id: string) => item(id, 'user', { text: 'soru' });
function partsOf(items: TranscriptItem[], active = false): GroupPart[] {
  const row = toChatRows(items, active)[0]!;
  if (row.kind === 'tools') return row.parts;
  if (row.kind === 'tool') return [{ key: row.key, kind: 'tool', entry: row.entry }];
  assert.ok(row.kind === 'thinking');
  return [{ key: row.key, kind: 'thinking', text: row.text, streaming: row.streaming }];
}

test('a finished run is counted; the files it changed are told once each', () => {
  assert.equal(stepSummary(partsOf([read('a'), read('b')])).text, '2 dosya okundu');
  assert.equal(stepSummary(partsOf([read('a'), edit('b', 'x.ts'), edit('c', 'x.ts'), edit('d', 'y.ts')])).text, '2 dosya düzenlendi, 1 dosya okundu');
  assert.equal(stepSummary(partsOf([item('t', 'thinking', { text: 'x' })])).text, 'Düşündü');
});

test('failures stand beside the count, and a failed edit is not a changed file', () => {
  const summary = stepSummary(partsOf([read('a'), edit('b', 'x.ts', { isError: true })]));
  assert.deepEqual([summary.text, summary.failed], ['1 düzenleme olmadı, 1 dosya okundu', '1 hata']);
  assert.equal(stepSummary(partsOf([read('a', { isError: true })])).failed, 'Hata');
  assert.equal(stepSummary(partsOf([read('a'), read('b')])).failed, null);
});

test('the running step is named while it runs, and nothing is once all have ended', () => {
  const live = partsOf([read('a'), item('b', 'tool', { tool: 'Bash', input: { command: 'npm test', description: 'Testleri çalıştır' } })], true);
  assert.match(runningStep(live)!, /Testleri çalıştır/);
  assert.equal(runningStep(partsOf([read('a'), read('b')], true)), null);
  assert.equal(runningStep(partsOf([item('t', 'thinking', { text: 'x' })], true)), 'Düşünüyor');
});

test('a failed command says so under its name', () => {
  const [part] = partsOf([item('a', 'tool', { tool: 'Bash', input: { command: 'npm test' }, completed: true, output: 'ℹ pass 3\nℹ fail 2\n' })]);
  assert.ok(part?.kind === 'tool');
  const detail = stepDetail(part!.entry)!;
  assert.match(detail.text, /2 test başarısız/);
  assert.equal(detail.failed, true);
});

test('a step without words of its own names its file', () => {
  const [part] = partsOf([edit('a', '/iş/src/x.ts')]);
  assert.ok(part?.kind === 'tool');
  assert.match(stepDetail(part!.entry)!.text, /^x\.ts/);
});

test('an answer ends at its last text and is copied whole; the one still being written has no buttons', () => {
  const rows = toChatRows([user('u1'), text('a1', 'Bir'), read('r'), text('a2', 'İki'), user('u2'), text('b1', 'Üç')], true);
  const key = (words: string) => rows.find((row) => row.kind === 'text' && row.text === words)!.key;
  assert.deepEqual([...answerEnds(rows, true)], [[key('İki'), 'Bir\n\nİki']]);
  assert.deepEqual([...answerEnds(rows, false)], [[key('İki'), 'Bir\n\nİki'], [key('Üç'), 'Üç']]);
});

test('a running turn whose newest row shows nothing moving says it is thinking', () => {
  assert.equal(waitsQuietly(toChatRows([user('u')], true), true), true);
  assert.equal(waitsQuietly(toChatRows([user('u'), read('a')], true), true), true);
  assert.equal(waitsQuietly(toChatRows([user('u'), text('a', 'yazıyor')], true), true), false);
  assert.equal(waitsQuietly(toChatRows([user('u'), read('a')], false), false), false);
});

test('only the last finished answer to a question can be asked again', async () => {
  const { retryOf } = await import('./step-summary.ts');
  const ask = (key: string) => ({ key, kind: 'user' as const, text: 'soru ' + key });
  const say = (key: string, source?: string) => ({ key, kind: 'text' as const, text: 'yanıt', ...(source ? { source } : {}) });
  const rows = [ask('1'), say('2'), ask('3'), say('4'), say('5')];
  assert.deepEqual(retryOf(rows, false), { at: '5', question: rows[2] });
  assert.equal(retryOf(rows, true), null);
  assert.equal(retryOf([ask('1'), say('2'), ask('3')], false), null);
  assert.equal(retryOf([say('1')], false), null);
  assert.equal(retryOf([ask('1'), say('2'), say('3', 'Sabah özeti')], false), null);
});

test('the sheet tells each kind in one line with what it was for; a yes that was given does not cut a run in two', async () => {
  const { saidAbove, stepGroups } = await import('./step-summary.ts');
  const run = (id: string, description: string, extra: Partial<TranscriptItem> = {}) => item(id, 'tool', { tool: 'Bash', input: { command: 'x', description }, completed: true, output: 'ok', ...extra });
  const yes = item('p', 'approval', { approvalId: 'ap', tool: 'Bash', input: { command: 'x' }, decision: 'once' } as Partial<TranscriptItem>);
  const rows = toChatRows([user('u'), text('t', 'Testlere bakıyorum.'), run('a', 'Derle'), yes, read('r', { input: { file_path: '/x/a.ts' } }), run('b', 'Testleri çalıştır', { code: '1' }), item('h', 'thinking', { text: 'hm' })], false);
  assert.deepEqual(rows.map((row) => row.kind), ['user', 'text', 'tools']);
  const group = rows[2]!;
  assert.ok(group.kind === 'tools');
  assert.deepEqual(stepGroups(group.parts).map(({ title, hint, failed }) => [title, hint, failed]),
    [['2 komut çalıştırıldı', 'Derle, Testleri çalıştır', '1 hata'], ['1 dosya okundu', 'a.ts', null], ['Düşündü', null, null]]);
  assert.equal(saidAbove(rows, group.key), 'Testlere bakıyorum.');
  const no = { ...yes, decision: 'deny' } as TranscriptItem;
  assert.deepEqual(toChatRows([run('a', 'Derle'), no, run('b', 'Dene')], false).map((row) => row.kind), ['tool', 'approval', 'tool']);
});
