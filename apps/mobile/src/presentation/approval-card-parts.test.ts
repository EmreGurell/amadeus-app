import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { emptyTranscript, transcriptReducer, type StreamEvent } from '@amadeus/chat-core';
import { toChatRows } from './chat-view-model.ts';
import { sans } from './font-family.ts';
import * as theme from './theme.ts';

// K2: the approval card as drawn, from the gateway's event to the elements on the screen.
interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
const flatten = (style: any): any => Array.isArray(style) ? Object.assign({}, ...style.filter(Boolean).map(flatten)) : style;
const textOf = (node: Element): string => [node.props.children].flat(Infinity).filter((child) => typeof child === 'string').join('');

function draw(event: Partial<StreamEvent>): Element[] {
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
    react: { useState: (value: unknown) => [value, () => {}], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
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
  const { items } = transcriptReducer(emptyTranscript, { type: 'event', id: 't:1',
    event: { type: 'approval_request', approval_id: 'ap-1', tool: 'Bash', risk: 'exec', ...event } });
  const row = toChatRows(items, true)[0]!;
  assert.equal(row.kind, 'approval');
  const card = exports.MessageRow({ row });
  return nodes(card.type(card.props));
}

const ONCE_NOTE = 'Bu komut yalnız tek seferlik onaylanabilir.';
const single: Partial<StreamEvent> = { input: { command: 'rm x' }, summary: 'rm x', signatures: ['Bash:rm'], once_only: true };

test('each part is one line with its state; the reason follows and the once-only note says why', () => {
  const long = `npm run ${'x'.repeat(400)}`;
  const drawn = draw({ input: { command: `ls && ${long} && rm -rf x` }, once_only: true,
    parts: [{ command: 'ls', status: 'allowed' }, { command: long, status: 'needs_approval' },
      { command: 'rm -rf x', status: 'once_only', reason: 'silme komutu kalıcı izin almaz' }],
    always_unavailable_reason: 'rm -rf x: silme komutu kalıcı izin almaz' });
  const find = (text: string) => drawn.find((node) => node.type === 'Text' && textOf(node) === text)!;
  for (const command of ['ls', long, 'rm -rf x']) {
    assert.equal(find(command).props.numberOfLines, 1);
    assert.equal(flatten(find(command).props.style).fontFamily, 'Menlo');
  }
  assert.equal(flatten(find('İzinli').props.style).color, theme.colors.mutedForeground);
  assert.equal(flatten(find('Onay bekliyor').props.style).color, theme.colors.foreground);
  assert.equal(flatten(find('Yalnız bu sefer').props.style).color, theme.colors.foreground);
  assert.ok(find('silme komutu kalıcı izin almaz'));
  assert.deepEqual(drawn.filter((node) => node.props.accessibilityLabel).map((node) => node.props.accessibilityLabel),
    ['ls, İzinli', `${long}, Onay bekliyor`, 'rm -rf x, Yalnız bu sefer, silme komutu kalıcı izin almaz']);
  assert.ok(find(`${ONCE_NOTE} Neden: rm -rf x: silme komutu kalıcı izin almaz`));
  assert.deepEqual(drawn.filter((node) => node.type === 'Button').map((node) => node.props.label), ['Reddet', 'Sadece bu seferlik']);
});

test('without readable parts the card draws exactly what it drew before', () => {
  const plain = (event: Partial<StreamEvent>) => JSON.stringify(draw(event));
  const before = plain(single);
  for (const parts of [null, [], 'ls', {}, [null, 4, { command: 1, status: 'allowed' }, { status: 'allowed' }]]) {
    assert.equal(plain({ ...single, parts, always_unavailable_reason: 'neden' }), before);
  }
  const drawn = draw(single);
  assert.equal(drawn.some((node) => node.props.accessibilityLabel), false);
  assert.ok(drawn.some((node) => node.type === 'Text' && textOf(node) === ONCE_NOTE));
});
