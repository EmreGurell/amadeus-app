import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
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

function load(file: string, mocks: Record<string, unknown>) {
  const exports: Record<string, any> = {};
  const code = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return exports;
}

const fonts = { font: { mono: 'Menlo', sans: 'System' }, sans };

test('user bubble is mono 14px, radius.lg and 95% of the column (user decision 1 Nov; desktop message.tsx:57-58)', () => {
  const { MessageRow } = load('./components/MessageRow.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState: () => [false, () => {}], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Animated: { View: 'Animated.View' }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    'react-native-svg': { __esModule: true, default: 'Svg', Line: 'Line' },
    './sidebar/ChatActivity.tsx': { useActivityMotion: () => ({ interpolate: () => 1 }) },
    '../font.ts': fonts,
    '../theme.ts': theme, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' },
    './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    '../command-result.ts': commandResult,
  });
  const bubble = nodes(MessageRow({ row: { key: 'u', kind: 'user', text: 'selam' } }))
    .find((n) => n.type === 'Text' && n.props.children === 'selam')!;
  const style = flatten(bubble.props.style);
  assert.equal(style.fontFamily, 'Menlo');
  assert.equal(style.fontSize, 14);
  assert.equal(style.lineHeight, 20);
  assert.equal(style.borderRadius, theme.radius.lg);
  assert.equal(style.borderRadius, 10);
  assert.equal(style.maxWidth, '95%');
  assert.equal(style.paddingHorizontal, 16);
  assert.equal(style.paddingVertical, 12);
});

test('assistant Markdown body is mono 14px with a 24px line; headings and inline code stay mono', () => {
  const { markdownStyle } = load('./components/MarkdownText.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { memo: (c: unknown) => c, useMemo: (f: () => unknown) => f() },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Linking: {}, ScrollView: 'ScrollView', Text: 'Text', View: 'View' },
    '@ronradtke/react-native-markdown-display': { __esModule: true, default: 'Markdown', createMarkdownIt: () => ({}), parser: () => [] },
    '../font.ts': fonts,
    '../markdown-model.ts': { imagePlaceholder: () => '', safeLinkUrl: () => null },
    '../theme.ts': theme,
  });
  assert.equal(markdownStyle.body.fontFamily, 'Menlo');
  assert.equal(markdownStyle.body.fontSize, 14);
  assert.equal(markdownStyle.body.lineHeight, 24);
  assert.equal(markdownStyle.heading3.fontSize, 14);
  assert.equal(markdownStyle.heading3.fontFamily, 'Menlo');
  assert.equal(markdownStyle.code_inline.fontFamily, 'Menlo');
});

test('message list spaces rows by 20 and the chat screen uses a 16 horizontal padding (desktop chat-messages.tsx:100)', () => {
  const list = readFileSync(new URL('./components/MessageList.tsx', import.meta.url), 'utf8');
  assert.match(list, /content: \{ gap: spacing\.xl,/);
  assert.equal(theme.spacing.xl, 20);
  const chat = readFileSync(new URL('./components/ChatView.tsx', import.meta.url), 'utf8');
  assert.match(chat, /<Screen padding=\{spacing\.lg\}>/);
  assert.equal(theme.spacing.lg, 16);
});
