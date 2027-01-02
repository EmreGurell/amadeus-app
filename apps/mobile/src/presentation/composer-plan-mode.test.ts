import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import * as theme from './theme.ts';

// Light render test of components/Composer.tsx.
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
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Text: 'Text', TextInput: 'TextInput', View: 'View', useColorScheme: () => 'dark' },
    '../font.ts': { font: { sans: 'System' }, sans },
    '../navigation.ts': { icons: { send: 'arrow-up', stop: 'square' } },
    '../theme.ts': theme,
    './Icon.tsx': { Icon: 'Icon' }, './AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' }, './ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' }, './Motion.tsx': { Beam: 'Beam', Press: 'Press' },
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
const pressed = (all: Element[], label: string) => all.find((n) => n.type === 'Press' && n.props.label === label);

test('the plan chip is there only while plan mode is on, and a touch turns it off', () => {
  let off = 0;
  assert.equal(pressed(renderComposer({ onPlanOff() {} }), 'Plan modunu kapat'), undefined);
  pressed(renderComposer({ planMode: true, onPlanOff: () => { off += 1; } }), 'Plan modunu kapat')!.props.onPress();
  assert.equal(off, 1);
});

test('"+" needs something to open, and the model is a button only while it can be changed', () => {
  assert.equal(pressed(renderComposer({}), 'Ekle'), undefined);
  assert.ok(pressed(renderComposer({ onPlus() {} }), 'Ekle'));
  const model = { name: 'Opus', effort: 'Yüksek' };
  assert.ok(pressed(renderComposer({ model: { ...model, onPress() {} } }), 'Model: Opus, Yüksek'));
  const fixed = renderComposer({ model });
  assert.equal(pressed(fixed, 'Model: Opus, Yüksek'), undefined);
  assert.ok(fixed.some((n) => n.type === 'Text' && n.props.children === 'Opus'));
  assert.ok(!fixed.some((n) => n.type === 'ProviderLogo'));
  assert.equal(renderComposer({ model: { ...model, brand: 'claude' } }).find((n) => n.type === 'ProviderLogo')!.props.brand, 'claude');
  const bot = renderComposer({ model: { ...model, brand: 'claude', avatar: { kind: 'portrait', name: 'Asistan', portrait: 'yildiz' } } });
  assert.ok(bot.some((n) => n.type === 'AgentAvatar') && !bot.some((n) => n.type === 'ProviderLogo'));
});

test('an empty draft offers to stop a running turn, a typed one is sent; without text there is nothing to send', () => {
  const running = renderComposer({ onStop() {}, streaming: true });
  assert.equal(pressed(running, 'Durdur')!.props.disabled, false);
  assert.equal(running.find((n) => n.type === 'Beam')!.props.on, true);
  assert.equal(pressed(renderComposer({ value: 'x', onStop() {}, streaming: true }), 'Gönder')!.props.disabled, false);
  assert.equal(pressed(renderComposer({}), 'Gönder')!.props.disabled, true);
  assert.equal(pressed(renderComposer({ value: 'x', sendBlocked: true }), 'Gönder')!.props.disabled, true);
});
