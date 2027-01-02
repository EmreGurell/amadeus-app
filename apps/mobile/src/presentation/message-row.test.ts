import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import { toChatRows, type ToolEntry } from './chat-view-model.ts';
import * as theme from './theme.ts';

interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
const flatten = (style: any): any => Array.isArray(style) ? Object.assign({}, ...style.filter(Boolean).map(flatten)) : style;

function toolHarness(entry: ToolEntry) {
  let open = false;
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState: () => [open, (value: boolean) => { open = value; }], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Animated: { View: 'Animated.View' }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    'react-native-svg': { __esModule: true, default: 'Svg', Line: 'Line' },
    './sidebar/ChatActivity.tsx': { useActivityMotion: () => ({ interpolate: () => 1 }) },
    '../font.ts': { font: { mono: 'Menlo', sans: 'System' }, sans },
    '../theme.ts': theme, './LiveText.tsx': { LiveText: 'LiveText' }, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' }, './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    './Steps.tsx': { Steps: 'Steps' }, '../confirm-owner.ts': { confirmOwner: async () => true },
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/MessageRow.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  const render = () => {
    const row = exports.MessageRow({ row: { key: entry.key, kind: 'tool', entry } });
    return nodes(row.type(row.props));
  };
  // The loaded module, for rows other than a tool line.
  return Object.assign(render, { MessageRow: exports.MessageRow as (props: Record<string, unknown>) => { type: unknown; props: Record<string, unknown> } });
}

// H2.9b: a question row is the question card, handed the answer callback.
test('a question row renders the question card with the answer callback', () => {
  const toolRow = toChatRows([{ id: 'a', kind: 'tool', tool: 'Read', input: {} }], true)[0]!;
  assert.ok(toolRow.kind === 'tool');
  const { MessageRow } = toolHarness(toolRow.entry);
  const input = { questions: [{ question: 'Hangisi?', header: 'Seçim', multiSelect: false,
    options: [{ label: 'A', description: '' }, { label: 'B', description: '' }] }] };
  const row = toChatRows([{ id: 'q', kind: 'approval', approvalId: 'ap-q', tool: 'AskUserQuestion', input }], true)[0]!;
  assert.equal(row.kind, 'question');
  const onAnswer = () => {};
  const element = MessageRow({ row, onAnswer });
  assert.equal(element.type, 'QuestionCard');
  assert.equal(element.props.onAnswer, onAnswer);
  assert.equal(element.props.card, (row as { card: unknown }).card);
});

// H8.2-4: a plugin install request row is its card, handed the answer callback (dismissal only).
test('a plugin install request row renders its card with the answer callback', () => {
  const toolRow = toChatRows([{ id: 'a', kind: 'tool', tool: 'Read', input: {} }], true)[0]!;
  assert.ok(toolRow.kind === 'tool');
  const { MessageRow } = toolHarness(toolRow.entry);
  const input = { source: 'https://github.com/acme/tools.git', reason: 'gerekli' };
  const row = toChatRows([{ id: 'q', kind: 'approval', approvalId: 'ap-p', tool: 'RequestPluginInstall', input }], true)[0]!;
  assert.equal(row.kind, 'plugin_install');
  const onAnswer = () => {};
  const element = MessageRow({ row, onAnswer });
  assert.equal(element.type, 'PluginInstallCard');
  assert.equal(element.props.onAnswer, onAnswer);
});

// H7.3a-2: the model's notice to the person: a small icon, the title in medium weight, the plain text and the time.
test('a notice row shows its icon, title, selectable plain text and time; absent parts draw nothing', () => {
  const toolRow = toChatRows([{ id: 'a', kind: 'tool', tool: 'Read', input: {} }], true)[0]!;
  assert.ok(toolRow.kind === 'tool');
  const { MessageRow } = toolHarness(toolRow.entry);
  const full = nodes(MessageRow({ row: { key: 'n', kind: 'notice', text: '**Testler** geçti', title: 'Derleme', time: '13:05' } }));
  assert.equal(full.find((node) => node.type === 'Icon')!.props.name, 'Bell');
  const title = full.find((node) => node.type === 'Text' && node.props.children === 'Derleme')!;
  assert.equal(flatten(title.props.style).color, theme.colors.foreground);
  assert.ok(full.some((node) => node.type === 'Text' && node.props.selectable === true));
  assert.ok(full.some((node) => node.type === 'Text' && [node.props.children].flat().includes('**Testler** geçti')));
  assert.ok(full.some((node) => node.type === 'Text' && node.props.children === '13:05'));
  assert.equal(full.some((node) => node.type === 'MarkdownText'), false);
  const bare = nodes(MessageRow({ row: { key: 'n', kind: 'notice', text: 'bitti' } }));
  assert.deepEqual(bare.filter((node) => node.type === 'Text').flatMap((node) => [node.props.children].flat())
    .filter((child) => typeof child === 'string'), ['bitti']);
});

// H7.3c-2: files from the model: icon, name, size and caption. Nothing to press: the phone cannot open them yet.
test('a files row shows each file and where it can be opened, as plain text and without an action', () => {
  const toolRow = toChatRows([{ id: 'a', kind: 'tool', tool: 'Read', input: {} }], true)[0]!;
  assert.ok(toolRow.kind === 'tool');
  const { MessageRow } = toolHarness(toolRow.entry);
  const row = { key: 'f', kind: 'files', caption: '**Haftalık** rapor', time: '13:05', files: [
    { key: 'a1', name: 'rapor.pdf', image: false, detail: 'PDF · 2 KB', hint: 'Masaüstünde açılabilir' },
    { key: 'a2', name: 'grafik.png', image: true, detail: 'Görsel · 3 MB', hint: 'Masaüstünde indirilebilir' }] };
  const all = nodes(MessageRow({ row }));
  const texts = all.filter((node) => node.type === 'Text').map((node) => node.props.children);
  for (const text of ['**Haftalık** rapor', '13:05']) assert.ok(texts.includes(text), text);
  // Each file's own line says what the desktop does with it.
  assert.deepEqual(texts.slice(2), ['rapor.pdf', 'PDF · 2 KB', 'Masaüstünde açılabilir', 'grafik.png', 'Görsel · 3 MB', 'Masaüstünde indirilebilir']);
  assert.deepEqual(all.filter((node) => node.type === 'Icon').map((node) => node.props.name), ['FileText', 'Image']);
  assert.equal(all.find((node) => node.props.children === 'rapor.pdf')!.props.numberOfLines, 1);
  assert.equal(all.some((node) => node.type === 'MarkdownText' || node.type === 'TouchableOpacity'), false);
  const bare = nodes(MessageRow({ row: { key: 'f', kind: 'files', files: [row.files[0]] } }));
  assert.deepEqual(bare.filter((node) => node.type === 'Text').map((node) => node.props.children), ['rapor.pdf', 'PDF · 2 KB', 'Masaüstünde açılabilir']);
});

// H7.3d-2: a page from the model: the phone says what it is and where it can be looked at, and draws none of it.
test('a page row shows title, version, size, time and where it can be seen, as plain text and without an action', () => {
  const toolRow = toChatRows([{ id: 'a', kind: 'tool', tool: 'Read', input: {} }], true)[0]!;
  assert.ok(toolRow.kind === 'tool');
  const { MessageRow } = toolHarness(toolRow.entry);
  const row = { key: 'p', kind: 'page', title: '**Satış** raporu', time: '13:05', detail: 'sürüm 2 · 2 KB', hint: 'Masaüstünde görüntülenebilir' };
  const all = nodes(MessageRow({ row }));
  assert.deepEqual(all.filter((node) => node.type === 'Text').map((node) => node.props.children),
    ['**Satış** raporu', 'sürüm 2 · 2 KB', 'Masaüstünde görüntülenebilir', '13:05']);
  assert.deepEqual(all.filter((node) => node.type === 'Icon').map((node) => node.props.name), ['AppWindow']);
  assert.equal(all.some((node) => ['MarkdownText', 'TouchableOpacity', 'WebView'].includes(String(node.type))), false);
  const bare = nodes(MessageRow({ row: { key: 'p', kind: 'page', title: 'Rapor', detail: '', hint: 'Açılacak sayfa yok' } }));
  assert.deepEqual(bare.filter((node) => node.type === 'Text').map((node) => node.props.children), ['Rapor', 'Açılacak sayfa yok']);
});

test('a tool, a run of tools and a thought all go to the one-line steps', () => {
  const items = [{ id: 'a', kind: 'tool', tool: 'Read', input: {}, completed: true }, { id: 'b', kind: 'tool', tool: 'Bash', input: {}, completed: true }] as const;
  const one = toChatRows([...items.slice(0, 1)], true)[0]!, run = toChatRows([...items], true)[0]!;
  assert.ok(one.kind === 'tool' && run.kind === 'tools');
  const { MessageRow } = toolHarness(one.entry);
  assert.equal(MessageRow({ row: one }).type, 'Steps');
  assert.equal(MessageRow({ row: run }).type, 'Steps');
  assert.equal(MessageRow({ row: run }).props.parts, run.parts);
  assert.equal(MessageRow({ row: { key: 't', kind: 'thinking', text: 'x', streaming: true } }).type, 'Steps');
});
