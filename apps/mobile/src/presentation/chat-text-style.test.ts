import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import * as theme from './theme.ts';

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

test('what the person wrote stands in a soft bubble in the reading size (Penpot 3.1)', () => {
  const { MessageRow } = load('./components/MessageRow.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState: () => [false, () => {}], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Animated: { View: 'Animated.View' }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    'react-native-svg': { __esModule: true, default: 'Svg', Line: 'Line' },
    './sidebar/ChatActivity.tsx': { useActivityMotion: () => ({ interpolate: () => 1 }) },
    '../font.ts': fonts,
    '../theme.ts': theme, './LiveText.tsx': { LiveText: 'LiveText' }, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' },
    './ContextGauge.tsx': { ContextGauge: 'ContextGauge' }, './PlanApprovalCard.tsx': { PlanApprovalCard: 'PlanApprovalCard' },
    './QuestionCard.tsx': { QuestionCard: 'QuestionCard' },
    './PluginInstallCard.tsx': { PluginInstallCard: 'PluginInstallCard' },
    './Steps.tsx': { Steps: 'Steps' }, '../confirm-owner.ts': { confirmOwner: async () => true },
  });
  const all = nodes(MessageRow({ row: { key: 'u', kind: 'user', text: 'selam' } }));
  const words = all.find((n) => n.type === 'Text' && n.props.children === 'selam')!;
  const bubble = all.find((n) => n.type === 'View' && n.props.children === words)!;
  assert.equal(flatten(words.props.style).fontFamily, 'System');
  assert.equal(flatten(words.props.style).fontSize, 17);
  assert.equal(flatten(words.props.style).lineHeight, 25);
  assert.equal(flatten(bubble.props.style).borderRadius, 24);
  assert.equal(flatten(bubble.props.style).maxWidth, '82%');
});

test('an answer is read in Inter 17 on 25; only code is mono', () => {
  const { markdownStyle } = load('./components/MarkdownText.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { memo: (c: unknown) => c, useMemo: (f: () => unknown) => f() },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Linking: {}, ScrollView: 'ScrollView', Text: 'Text', View: 'View' },
    '@ronradtke/react-native-markdown-display': { __esModule: true, default: 'Markdown', createMarkdownIt: () => ({}), parser: () => [] },
    '../font.ts': fonts,
    '../markdown-model.ts': { imagePlaceholder: () => '', safeLinkUrl: () => null },
    '../theme.ts': theme,
  });
  assert.equal(markdownStyle.body.fontFamily, 'System');
  assert.equal(markdownStyle.body.fontSize, 17);
  assert.equal(markdownStyle.body.lineHeight, 25);
  assert.notEqual(markdownStyle.heading3.fontFamily, 'Menlo');
  assert.equal(markdownStyle.code_inline.fontFamily, 'Menlo');
});
