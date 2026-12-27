import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import type { TranscriptItem } from '@amadeus/chat-core';
import { toChatRows } from './chat-view-model.ts';
import * as theme from './theme.ts';
import * as commandResult from './command-result.ts';

// Desktop apps/dashboard-v2/tests/tool-group-fold.test.tsx: thinking and tools share a group; two TOOLS are required,
// a group starts open while running / failed / thinking and the reader's toggle wins afterwards.

interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
const flatten = (style: any): any => Array.isArray(style) ? Object.assign({}, ...style.filter(Boolean).map(flatten)) : style;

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

// Group rows are nested components: render them in place so their icons, timeline lines and labels are visible too.
// The element itself stays in the list (its props carry `entry` / `streaming`).
const NESTED = ['ToolLine', 'Thinking', 'TimelineLine'];
function deep(list: Element[]): Element[] {
  return list.flatMap((n) => typeof n.type === 'function' && NESTED.includes(n.type.name)
    ? [n, ...deep(nodes(n.type(n.props)))] : [n]);
}

// A render that keeps hook state between calls, so the group's own toggle can be exercised.
function groupHarness(initial: TranscriptItem[], active: boolean) {
  const states: unknown[] = [];
  let slot = 0;
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState: (value: unknown) => {
      const index = slot++;
      if (!(index in states)) states[index] = value;
      return [states[index], (next: unknown) => { states[index] = next; }];
    }, useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Animated: { View: 'Animated.View' }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    'react-native-svg': { __esModule: true, default: 'Svg', Line: 'Line' },
    './sidebar/ChatActivity.tsx': { useActivityMotion: () => ({ interpolate: () => 1 }) },
    '../font.ts': { font: { mono: 'Menlo', sans: 'System' }, sans },
    '../theme.ts': theme, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' },
    './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    '../command-result.ts': commandResult,
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/MessageRow.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  // `items` change between renders as the turn progresses, while the mounted group keeps its state.
  let items = initial;
  return {
    update(next: TranscriptItem[], nextActive = active) { items = next; active = nextActive; },
    render() {
      slot = 0;
      const element = exports.MessageRow({ row: toChatRows(items, active)[0]! });
      return deep(nodes(element.type(element.props)));
    },
  };
}

test('a group opens by its default and keeps the reader\'s choice when the turn progresses', () => {
  const running = tool('b', { completed: false });
  const view = groupHarness([tool('a'), running], true);
  const header = () => view.render().find(n => n.type === 'TouchableOpacity')!;
  const bodyDrawn = () => view.render().some(n => n.props.entry !== undefined);
  assert.ok(flatten(header().props.style).minHeight >= 40);
  // Running: starts open.
  assert.equal(header().props.accessibilityState.expanded, true);
  assert.equal(bodyDrawn(), true);
  // Untouched, it folds by itself once everything finished.
  view.update([tool('a'), tool('b')]);
  assert.equal(header().props.accessibilityState.expanded, false);
  assert.equal(bodyDrawn(), false);
  // The reader opens it; a later render that would fold it by default leaves it open.
  header().props.onPress();
  assert.equal(header().props.accessibilityState.expanded, true);
  view.update([tool('a'), tool('b'), tool('c')]);
  assert.equal(header().props.accessibilityState.expanded, true);
  // Closed by the reader while running stays closed after it finishes, and after it fails.
  const second = groupHarness([tool('a'), running], true);
  const toggle = () => second.render().find(n => n.type === 'TouchableOpacity')!;
  toggle().props.onPress();
  assert.equal(toggle().props.accessibilityState.expanded, false);
  second.update([tool('a'), tool('b')]);
  assert.equal(toggle().props.accessibilityState.expanded, false);
  second.update([tool('a'), tool('b', { isError: true })]);
  assert.equal(toggle().props.accessibilityState.expanded, false);
});

test('an open group draws its thinking and tool rows in order, and a failed group colors its label', () => {
  const view = groupHarness([tool('a'), think('t', { text: 'neden' }), tool('b', { isError: true })], false);
  const root = view.render();
  const rows = root.filter(n => n.props.entry !== undefined || n.props.streaming !== undefined);
  assert.deepEqual(rows.map((n) => n.props.entry ? ['tool', n.props.entry.key] : ['thinking', n.props.text]),
    [['tool', 'a'], ['thinking', 'neden'], ['tool', 'b']]);
  const label = root.find(n => n.type === 'Text' && n.props.children === '2 araç · 1 hata')!;
  assert.equal(flatten(label.props.style).color, theme.colors.error);
  // Desktop dropped the group icon and the folded summary: the header is the label and a chevron.
  const header = root.find(n => n.type === 'TouchableOpacity')!;
  assert.deepEqual(Array.from(nodes(header.props.children).filter(n => n.type === 'Icon'), n => n.props.name), ['ChevronDown']);
});

const dashedLines = (root: Element[]) => root.filter(n => n.type === 'Line');
const dots = (root: Element[]) => root.filter(n => flatten(n.props.style)?.backgroundColor === theme.colors.foreground && flatten(n.props.style)?.width === 6);
const pulsing = (root: Element[]) => root.filter(n => n.props.active === true);

test('a dashed line joins consecutive steps; it also leads into the dot while the newest group works', () => {
  // Finished (open because a call failed): a line after every step but the last, and no dot.
  const done = groupHarness([tool('a'), think('t'), tool('b', { isError: true })], false).render();
  const lines = dashedLines(done);
  assert.equal(lines.length, 2);
  assert.equal(lines[0]!.props.stroke, theme.colors.panelBorder);
  assert.equal(lines[0]!.props.strokeWidth, 1);
  assert.ok(lines[0]!.props.strokeDasharray);
  assert.equal(dots(done).length, 0);
  // Running newest group: the last step is joined to the trailing dot as well.
  const live = groupHarness([tool('a'), tool('b', { completed: false })], true).render();
  assert.equal(dashedLines(live).length, 2);
  assert.equal(dots(live).length, 1);
});

test('only the newest group of a streaming turn pulses and shows the dot', () => {
  // Text follows the group: it is no longer the newest activity, so nothing animates.
  const older = groupHarness([tool('a'), tool('b', { completed: false }), text('x')], true).render();
  assert.equal(dots(older).length, 0);
  assert.equal(pulsing(older).length, 0);
  // As the turn's newest item the running icon and the dot pulse.
  const latest = groupHarness([tool('a'), tool('b', { completed: false })], true).render();
  assert.equal(pulsing(latest).length, 2);
  // A finished call in a streaming turn stays still.
  assert.equal(pulsing(groupHarness([tool('a'), tool('b')], true).render()).length, 0);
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

test('a thinking row reads "Düşünüyor…" and pulses while streaming, "Düşünme tamamlandı" afterwards (desktop :1115-1117)', () => {
  const items = [think('t', { text: 'neden' })];
  const live = groupHarness(items, true).render();
  assert.ok(live.some(n => n.type === 'Text' && n.props.children === 'Düşünüyor…'));
  assert.equal(pulsing(live).length, 1);
  // A streaming thinking panel starts open.
  assert.ok(live.some(n => n.props.children === 'neden' && n.props.selectable));
  const done = groupHarness(items, false).render();
  assert.ok(done.some(n => n.type === 'Text' && n.props.children === 'Düşünme tamamlandı'));
  assert.equal(pulsing(done).length, 0);
  assert.equal(done.some(n => n.props.children === 'neden'), false);
  assert.ok(flatten(done.find(n => n.type === 'TouchableOpacity')!.props.style).minHeight >= 40);
  // Inside a group the same label applies to the streaming (last) thinking only.
  const grouped = groupHarness([tool('a'), tool('b'), think('t')], true).render();
  assert.ok(grouped.some(n => n.props.streaming === true));
});
