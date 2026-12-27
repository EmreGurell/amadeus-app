import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as theme from './theme.ts';

// Light render test of components/Composer.tsx: the "Plan modu" switch exists only when a handler is passed
// (ChatView passes one only for a Claude target; see application/chat-plan-mode.test.ts for that rule).
interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
function renderComposer(props: Record<string, unknown>): Element[] {
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, TextInput: 'TextInput', View: 'View' },
    '../font.ts': { font: { sans: 'System' } },
    '../navigation.ts': { icons: { send: 'arrow-up', stop: 'square' } },
    '../theme.ts': theme,
    './IconButton.tsx': { IconButton: 'IconButton' },
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/Composer.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return nodes(exports.Composer({ value: '', onChangeText() {}, onSubmit() {}, ...props }));
}
const planButton = (all: Element[]) => all.find((n) => n.type === 'IconButton' && n.props.label === 'Plan modu');

test('no plan switch without a handler (non-Claude target)', () => {
  assert.equal(planButton(renderComposer({ onAttach() {} })), undefined);
});

test('send and stop are round like desktop (chat-screen.tsx:152); attach and plan are rounded squares', () => {
  const all = renderComposer({ onAttach() {}, onPlanMode() {}, onStop() {}, streaming: true });
  const named = (label: string) => all.find((n) => n.type === 'IconButton' && n.props.label === label)!;
  assert.equal(named('Durdur').props.shape, 'circle');
  assert.equal(named('Dosya ekle').props.shape, undefined);
  assert.equal(named('Plan modu').props.shape, undefined);
  assert.equal(renderComposer({ value: 'x' }).find((n) => n.props.label === 'Gönder')!.props.shape, 'circle');
});

test('the switch shows its state and toggles it', () => {
  const calls: boolean[] = [];
  const off = planButton(renderComposer({ onPlanMode: (on: boolean) => calls.push(on) }))!;
  assert.equal(off.props.active, false);
  off.props.onPress();
  const on = planButton(renderComposer({ planMode: true, onPlanMode: (v: boolean) => calls.push(v) }))!;
  assert.equal(on.props.active, true);
  on.props.onPress();
  assert.deepEqual(calls, [true, false]);
  assert.ok(on.props.size >= 36);
});
