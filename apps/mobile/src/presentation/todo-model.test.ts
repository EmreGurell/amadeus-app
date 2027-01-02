import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { emptyTranscript, isMidTurnUser, transcriptReducer, type StreamEvent, type TranscriptItem } from '@amadeus/chat-core';
import { sans } from './font-family.ts';
import { toChatRows, type ChatRow } from './chat-view-model.ts';
import { hiddenTodoIds, isTodoWrite, isTurnStart, todoEntries } from './todo-model.ts';
import * as theme from './theme.ts';

const item = (id: string, kind: TranscriptItem['kind'], extra: Partial<TranscriptItem> = {}): TranscriptItem => ({ id, kind, ...extra });
const list = (...todos: [string, string, string?][]) => ({
  todos: todos.map(([content, status, activeForm]) => ({ content, status, ...(activeForm ? { active_form: activeForm } : {}) })),
});
const todo = (id: string, input: unknown, extra: Partial<TranscriptItem> = {}) =>
  item(id, 'tool', { tool: 'TodoWrite', input, completed: true, output: '1/3 tamamlandı', ...extra });
const applyEvents = (events: StreamEvent[]) => events.reduce(
  (state, event, index) => transcriptReducer(state, { type: 'event', id: `e${index}`, event }), emptyTranscript).items;
const read = (id: string) => item(id, 'tool', { tool: 'Read', completed: true, output: 'ok' });

test('TodoWrite is recognised under its native, bridge and legacy names only', () => {
  for (const name of ['TodoWrite', 'mcp__amadeus__TodoWrite', 'todo_write']) assert.equal(isTodoWrite(name), true, name);
  for (const name of ['Read', 'todo', undefined]) assert.equal(isTodoWrite(name), false, String(name));
});

test('entries come from the input like the desktop: bad entries skipped, both active form spellings read', () => {
  assert.equal(todoEntries(null), null);
  assert.equal(todoEntries({ todos: 'x' }), null);
  assert.deepEqual(todoEntries({ todos: [
    { content: 'Bir', status: 'completed' },
    { content: 'İki', status: 'in_progress', activeForm: 'İkiyi yapıyor' },
    { content: 'Üç', status: 'pending', active_form: 'Üçü yapıyor' },
    { content: 'Kötü', status: 'working' },
    { status: 'pending' },
  ] }), [
    { content: 'Bir', status: 'completed' },
    { content: 'İki', status: 'in_progress', activeForm: 'İkiyi yapıyor' },
    { content: 'Üç', status: 'pending', activeForm: 'Üçü yapıyor' },
  ]);
});

test('one card per turn: the last successful call; a failed call stays an ordinary row; the first call while it runs', () => {
  const items = [
    item('u1', 'user', { text: 'iş' }),
    todo('t1', list(['Bir', 'in_progress'], ['İki', 'pending'])),
    read('r1'),
    todo('t2', list(['Bir', 'completed'], ['İki', 'in_progress', 'İkiyi yapıyor'])),
    todo('t3', list(['a', 'in_progress'], ['b', 'in_progress']), { isError: true, output: 'en fazla bir görev in_progress olabilir' }),
    item('u2', 'user', { text: 'devam' }),
    todo('t4', list(['Üç', 'pending']), { completed: false, output: undefined }),
    todo('t5', list(['Üç', 'in_progress']), { completed: false, output: undefined }),
  ];
  assert.deepEqual([...hiddenTodoIds(items)].sort(), ['t1', 't5']);
  const rows = toChatRows(items, true);
  assert.deepEqual(rows.map((row) => [row.kind, row.key]), [
    ['user', 'u1'], ['tool', 'r1'], ['todo', 't2'], ['tool', 't3'], ['user', 'u2'], ['todo', 't4'],
  ]);
  const card = (rows[2] as Extract<ChatRow, { kind: 'todo' }>).card;
  assert.equal(card.title, 'Görevler · 1/2');
  assert.deepEqual(card.items.map((i) => [i.status, i.text]), [['completed', 'Bir'], ['in_progress', 'İkiyi yapıyor']]);
  assert.equal(card.statusText, undefined);
  // Not the streaming turn: nothing moves on the earlier card.
  assert.equal(card.spinning, false);
  const live = (rows[5] as Extract<ChatRow, { kind: 'todo' }>).card;
  assert.equal(live.status, 'running');
  assert.equal(live.statusText, 'Çalışıyor');
  assert.equal(live.spinning, true);
  // In history the unfinished call reads stopped and nothing spins.
  const history = toChatRows(items, false).at(-1) as Extract<ChatRow, { kind: 'todo' }>;
  assert.equal(history.card.statusText, 'Durduruldu');
  assert.equal(history.card.spinning, false);
});

// A mid-turn message (N41; the user_message event becomes a user item with input.mid_turn) belongs to the running
// turn: it neither splits the turn's one card nor ends that card's live state.
test('a mid-turn user message does not start a new turn for the task card', () => {
  const streamed = applyEvents([
    { type: 'text', delta: 'başlıyorum' },
    { type: 'tool_use', call_id: 't1', tool: 'TodoWrite', input: list(['Bir', 'in_progress'], ['İki', 'pending']) },
    { type: 'tool_result', call_id: 't1', output: '0/2 tamamlandı' },
    { type: 'user_message', delta: 'şunu da ekle', input_id: 'm1' },
    { type: 'tool_use', call_id: 't2', tool: 'TodoWrite', input: list(['Bir', 'completed'], ['İki', 'in_progress']) },
    { type: 'tool_result', call_id: 't2', output: '1/2 tamamlandı' },
  ]);
  const items = [item('u1', 'user', { text: 'iş' }), ...streamed];
  const mid = items.find((i) => i.kind === 'user' && i.id === 'm1');
  assert.ok(isMidTurnUser(mid), 'user_message is a mid-turn user item');
  const todos = items.filter((i) => i.kind === 'tool' && isTodoWrite(i.tool));
  assert.equal(todos.length, 2);
  assert.deepEqual([...hiddenTodoIds(items)], [todos[0]!.id]);
  const cards = toChatRows(items, true).filter((row): row is Extract<ChatRow, { kind: 'todo' }> => row.kind === 'todo');
  assert.equal(cards.length, 1);
  assert.equal(cards[0]!.key, todos[1]!.id);
  assert.equal(cards[0]!.card.title, 'Görevler · 1/2');
  assert.equal(cards[0]!.card.spinning, true);
  assert.equal(isTurnStart(mid!), false);
  assert.equal(isTurnStart(items[0]!), true);
});

test('a TodoWrite call neither joins nor splits a group of other tools', () => {
  const rows = toChatRows([read('a'), todo('t', list(['Bir', 'pending'])), read('b'), read('c')], false);
  assert.deepEqual(rows.map((row) => row.kind), ['tool', 'todo', 'tools']);
  // An input without a list falls back to the ordinary row.
  assert.deepEqual(toChatRows([todo('x', { foo: 1 })], false).map((row) => row.kind), ['tool']);
});

interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}

function render(row: ChatRow) {
  let open = true;
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState: (initial: boolean) => [open ?? initial, (value: boolean) => { open = value; }], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Animated: { View: 'Animated.View' }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    'react-native-svg': { __esModule: true, default: 'Svg', Line: 'Line' },
    './sidebar/ChatActivity.tsx': { useActivityMotion: () => ({ interpolate: () => 1 }) },
    '../font.ts': { font: { mono: 'Menlo', sans: 'System' }, sans },
    '../theme.ts': theme, './LiveText.tsx': { LiveText: 'LiveText' }, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' },
    './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    './Steps.tsx': { Steps: 'Steps' }, '../confirm-owner.ts': { confirmOwner: async () => true },
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/MessageRow.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return () => {
    const el = exports.MessageRow({ row });
    return nodes(el.type(el.props));
  };
}

test('the card draws the title, one status icon and text per item, and folds from its header', () => {
  const row = toChatRows([todo('t', list(['Bir', 'completed'], ['İki', 'in_progress', 'İkiyi yapıyor'], ['Üç', 'pending']))], false)[0]!;
  assert.equal(row.kind, 'todo');
  const draw = render(row);
  const texts = () => draw().filter((n) => n.type === 'Text').map((n) => n.props.children);
  assert.deepEqual(texts(), ['Görevler · 1/3', 'Bir', 'İkiyi yapıyor', 'Üç']);
  assert.deepEqual(draw().filter((n) => n.type === 'Icon').map((n) => n.props.name),
    ['ListTodo', 'ChevronDown', 'CircleCheck', 'LoaderCircle', 'Circle']);
  // Each item is one accessible element that names its status.
  assert.deepEqual(draw().filter((n) => n.type === 'View' && n.props.accessible).map((n) => n.props.accessibilityLabel),
    ['Bir, tamamlandı', 'İkiyi yapıyor, sürüyor', 'Üç, bekliyor']);
  const head = draw().find((n) => n.type === 'TouchableOpacity')!;
  assert.equal(head.props.accessibilityState.expanded, true);
  head.props.onPress();
  assert.deepEqual(texts(), ['Görevler · 1/3']);
});
