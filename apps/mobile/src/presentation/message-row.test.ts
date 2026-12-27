import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import { toChatRows, type ToolEntry } from './chat-view-model.ts';
import * as theme from './theme.ts';
import * as commandResult from './command-result.ts';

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
    '../theme.ts': theme, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' }, './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    '../command-result.ts': commandResult,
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

test('command rows show label and purpose instead of the raw command; details hold tool, parameters and the complete selectable command', () => {
  const command = `  printf 'hello'\n\t${'x'.repeat(5000)} `;
  const input = { command, description: 'Selam yaz' };
  const row = toChatRows([{ id: 'a', kind: 'tool', tool: 'Bash', input }], true)[0]!;
  assert.ok(row.kind === 'tool');
  const render = toolHarness(row.entry);
  const button = () => render().find(n => n.type === 'TouchableOpacity')!;
  const fullCommand = () => render().find(n => n.props.accessibilityLabel === 'Komut');
  assert.equal(render().find(n => n.type === 'Icon')!.props.name, 'SquareTerminal');
  assert.ok(render().some(n => n.type === 'Text' && n.props.children === 'Komut çalıştır'));
  const description = render().find(n => n.type === 'Text' && n.props.children === '| Selam yaz')!;
  assert.equal(description.props.numberOfLines, 1);
  assert.equal(description.props.ellipsizeMode, 'tail');
  assert.equal(flatten(description.props.style).flex, 1);
  assert.equal(flatten(description.props.style).color, theme.colors.textDim);
  assert.ok(render().some(n => n.type === 'Text' && n.props.children === 'Çalışıyor'));
  assert.equal(render().some(n => n.props.children === command), false);
  assert.ok(flatten(button().props.style).minHeight >= 40);
  assert.equal(button().props.disabled, false);
  assert.equal(fullCommand(), undefined);
  button().props.onPress();
  assert.equal(button().props.accessibilityState.expanded, true);
  assert.equal(fullCommand()!.props.children, command);
  assert.equal(fullCommand()!.props.selectable, true);
  assert.equal(fullCommand()!.props.numberOfLines, undefined);
  assert.equal(render().find(n => n.props.accessibilityLabel === 'Araç')!.props.children, 'Bash');
  assert.equal(render().find(n => n.props.accessibilityLabel === 'Parametreler')!.props.children, JSON.stringify(input, null, 2));
  button().props.onPress();
  assert.equal(fullCommand(), undefined);
});

test('a parameter-only tool row is expandable and shows the kind icon; failures turn label, icon and status red', () => {
  const row = toChatRows([{ id: 'a', kind: 'tool', tool: 'mcp__docs__read', input: { id: 7 }, isError: true, completed: true }], false)[0]!;
  assert.ok(row.kind === 'tool');
  const render = toolHarness(row.entry);
  const button = () => render().find(n => n.type === 'TouchableOpacity')!;
  assert.equal(button().props.disabled, false);
  assert.equal(render().find(n => n.type === 'Icon')!.props.name, 'FileSearch');
  assert.equal(render().find(n => n.type === 'Icon')!.props.color, theme.colors.error);
  const label = render().find(n => n.type === 'Text' && n.props.children === 'İçeriği oku')!;
  assert.equal(flatten(label.props.style).color, theme.colors.error);
  const status = render().find(n => n.type === 'Text' && n.props.children === 'Hata')!;
  assert.equal(flatten(status.props.style).color, theme.colors.error);
  assert.equal(render().some(n => n.props.accessibilityLabel === 'Parametreler'), false);
  button().props.onPress();
  assert.equal(render().find(n => n.props.accessibilityLabel === 'Parametreler')!.props.children, JSON.stringify({ id: 7 }, null, 2));
});

test('each activity kind maps to its lucide icon (desktop message-parts.tsx:813-819, strokeWidth 1.75)', () => {
  for (const [tool, icon] of [['Bash', 'SquareTerminal'], ['Read', 'FileSearch'], ['Grep', 'Search'], ['Edit', 'Pencil'],
    ['WebFetch', 'Globe2'], ['mcp__x__y', 'Plug'], ['custom', 'Wrench']] as const) {
    const row = toChatRows([{ id: 'a', kind: 'tool', tool }], false)[0]!;
    assert.ok(row.kind === 'tool');
    const mark = toolHarness(row.entry)().find(n => n.type === 'Icon')!;
    assert.equal(mark.props.name, icon, tool);
    assert.equal(mark.props.strokeWidth, 1.75, tool);
  }
});

test('command expansion keeps output and refusal notes; output-only rows still expand and empty rows stay disabled', () => {
  for (const command of [undefined, 'printf done']) {
    const entry: ToolEntry = { key: 'a', name: 'Bash', status: 'error', detail: 'output', note: 'denied',
      kind: 'command', label: 'Komut çalıştır', ...(command ? { command } : {}) };
    const render = toolHarness(entry);
    assert.ok(render().some(n => n.props.children === 'denied'));
    render().find(n => n.type === 'TouchableOpacity')!.props.onPress();
    assert.ok(render().some(n => n.props.children === 'output' && n.props.selectable));
    assert.equal(render().some(n => n.props.accessibilityLabel === 'Komut'), Boolean(command));
  }
  const render = toolHarness({ key: 'empty', name: 'Bash', status: 'running', detail: '', kind: 'command', label: 'Komut çalıştır' });
  assert.equal(render().find(n => n.type === 'TouchableOpacity')!.props.disabled, true);
});

test('finished command summaries sit beside the preview in text-dim, failures in the error color (desktop message-parts.tsx:829)', () => {
  for (const [command, output, expected, color] of [
    ['git commit -m x', '[main abc1234] x\n 1 file changed, 2 insertions(+)\n', 'abc1234 · 1 dosya · +2 −0', theme.colors.textDim],
    ['npm test', 'ℹ pass 5\nℹ fail 0\n', '5 geçti', theme.colors.textDim],
    ['npm test', 'ℹ pass 3\nℹ fail 2\n', '2 test başarısız · 3 geçti', theme.colors.error],
  ]) {
    const row = toChatRows([{ id: 'a', kind: 'tool', tool: 'Bash', completed: true,
      input: { command }, output }], false)[0]!;
    assert.ok(row.kind === 'tool');
    const render = toolHarness(row.entry);
    const result = render().find(n => n.type === 'Text' && n.props.children === expected)!;
    assert.ok(result);
    assert.equal(result.props.numberOfLines, 1);
    assert.equal(flatten(result.props.style).color, color);
    assert.equal(flatten(result.props.style).fontSize, 11);
    const children = render().find(n => n.type === 'TouchableOpacity')!.props.children;
    assert.equal(children[3].props.children, expected);
    assert.ok(flatten(render().find(n => n.type === 'TouchableOpacity')!.props.style).minHeight >= 40);
    render().find(n => n.type === 'TouchableOpacity')!.props.onPress();
    assert.ok(render().some(n => n.props.children === output && n.props.selectable));
  }
});
