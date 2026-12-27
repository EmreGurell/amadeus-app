import assert from 'node:assert/strict';
import test from 'node:test';
import { parseBoardTasks } from '@amadeus/chat-core';
import { NO_BOARD, boardOfChat, boardView, nextBoard } from './board-tasks-model.ts';

const raw = (id: string, status: string, over: object = {}) => ({ id, subject: `Görev ${id}`, status, blockedBy: [], ...over });
const nameOf = (id: string) => (id === 'coder' ? 'Kodcu' : id);
const view = (tasks: object[], expanded = false) => boardView(parseBoardTasks(tasks), nameOf, expanded);

test('no task, no board', () => {
  assert.equal(view([]), null);
});

test('heading counts done/total; rows go in progress, pending, completed', () => {
  const board = view([raw('1', 'completed'), raw('2', 'pending'), raw('3', 'in_progress'), raw('4', 'pending')])!;
  assert.equal(board.heading, 'Görevler · 1/4');
  assert.deepEqual(board.rows.map((row) => row.id), ['3', '2', '4', '1']);
  assert.equal(board.toggle, null);
});

test('a status has a mark and a word, not a colour alone', () => {
  const rows = view([raw('1', 'pending'), raw('2', 'in_progress'), raw('3', 'completed')])!.rows;
  assert.deepEqual(rows.map((row) => [row.id, row.mark, row.statusLabel, row.tone]),
    [['2', '◐', 'Sürüyor', 'running'], ['1', '○', 'Bekliyor', 'muted'], ['3', '✓', 'Tamamlandı', 'done']]);
});

test('owner name, activeForm only while in progress, blocked text only for a pending task', () => {
  const rows = view([raw('1', 'in_progress', { owner: 'coder', activeForm: 'Test yazıyor' }), raw('2', 'pending', { blockedBy: ['1'] }),
    raw('3', 'completed', { activeForm: 'bitti', blockedBy: ['1'], owner: 'x' }), raw('4', 'pending')])!.rows;
  const byId = Object.fromEntries(rows.map((row) => [row.id, row]));
  assert.equal(byId['1']!.ownerName, 'Kodcu');
  assert.equal(byId['1']!.activeForm, 'Test yazıyor');
  assert.equal(byId['2']!.blocked, '#1 bekleniyor');
  assert.equal(byId['2']!.ownerName, null);
  assert.equal(byId['3']!.activeForm, null);
  assert.equal(byId['3']!.blocked, null);
  assert.equal(byId['4']!.blocked, null);
  assert.equal(byId['1']!.a11yLabel, 'Sürüyor: Görev 1, Test yazıyor, Kodcu');
  assert.equal(byId['2']!.a11yLabel, 'Bekliyor: Görev 2, #1 bekleniyor');
});

test('more than 3 completed ones are collapsed behind a toggle; exactly 3 are not', () => {
  const three = view([raw('1', 'completed'), raw('2', 'completed'), raw('3', 'completed')])!;
  assert.equal(three.toggle, null);
  assert.equal(three.rows.length, 3);
  const four = [raw('1', 'completed'), raw('2', 'completed'), raw('3', 'completed'), raw('4', 'completed'), raw('5', 'pending')];
  const closed = view(four)!;
  assert.deepEqual(closed.rows.map((row) => row.id), ['5']);
  assert.deepEqual(closed.toggle, { label: 'Tamamlananlar · 4', expanded: false });
  const open = view(four, true)!;
  assert.deepEqual(open.rows.map((row) => row.id), ['5', '1', '2', '3', '4']);
  assert.equal(open.toggle!.expanded, true);
});

test('a hostile subject stays the plain string it is', () => {
  const [row] = view([raw('1', 'pending', { subject: '<b>x</b> **y**' })])!.rows;
  assert.equal(row!.subject, '<b>x</b> **y**');
});

test("another chat's board is not shown, also while the new chat's request is late or fails", () => {
  const tasks = parseBoardTasks([raw('1', 'pending')]);
  const board = nextBoard(NO_BOARD, 'chat-a', tasks);
  assert.equal(boardOfChat(board, 'chat-a'), tasks);
  assert.deepEqual(boardOfChat(board, 'chat-b'), []);
  assert.deepEqual(boardOfChat(board, null), []);
});

test('the same board again keeps the old object; another chat or a change replaces it', () => {
  const board = nextBoard(NO_BOARD, 'chat-a', parseBoardTasks([raw('1', 'pending')]));
  assert.equal(nextBoard(board, 'chat-a', parseBoardTasks([raw('1', 'pending')])), board);
  assert.notEqual(nextBoard(board, 'chat-a', parseBoardTasks([raw('1', 'completed')])), board);
  assert.notEqual(nextBoard(board, 'chat-b', parseBoardTasks([raw('1', 'pending')])), board);
});
