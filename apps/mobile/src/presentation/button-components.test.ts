import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as buttonStyle from './button-style.ts';
import { sans } from './font-family.ts';
import * as theme from './theme.ts';

// Light render tests of components/Button.tsx, IconButton.tsx and Field.tsx (same vm pattern as composer-plan-mode.test.ts).
interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
const flatten = (style: any): any => Array.isArray(style) ? Object.assign({}, ...style.filter(Boolean).map(flatten)) : style;
// The component runs in a separate vm realm; compare its values as plain JSON.
const plain = (value: unknown): unknown => JSON.parse(JSON.stringify(value));

function load(file: string, extra: Record<string, unknown>): Record<string, any> {
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    'react-native': { StyleSheet: { create: (s: unknown) => s, hairlineWidth: 1 }, Text: 'Text', TextInput: 'TextInput', TouchableOpacity: 'TouchableOpacity', View: 'View' },
    '../button-style.ts': buttonStyle, '../theme.ts': theme,
    '../font.ts': { font: { sans: 'System' }, sans },
    ...extra,
  };
  const code = ts.transpileModule(readFileSync(new URL(`./components/${file}`, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return exports;
}

const { Button } = load('Button.tsx', {});
const { IconButton } = load('IconButton.tsx', { './Icon.tsx': { Icon: 'Icon' } });
const touchable = (root: any) => nodes(root).find((n) => n.type === 'TouchableOpacity')!;

test('Button paints each desktop variant, as a 48 tall pill with a 16px medium label', () => {
  for (const variant of ['default', 'outline', 'secondary', 'ghost', 'destructive'] as const) {
    const root = Button({ label: 'Kaydet', variant, onPress() {} });
    const style = flatten(touchable(root).props.style);
    const look = buttonStyle.variantLooks[variant];
    assert.equal(style.backgroundColor, look.backgroundColor, variant);
    assert.equal(style.borderColor, look.borderColor, variant);
    assert.equal(style.borderRadius, 24, variant);
    assert.equal(style.minHeight, 48, variant);
    const label = nodes(root).find((n) => n.type === 'Text')!;
    const labelStyle = flatten(label.props.style);
    assert.equal(label.props.children, 'Kaydet');
    assert.equal(labelStyle.color, look.color, variant);
    assert.equal(labelStyle.fontSize, 16);
    assert.equal(labelStyle.fontFamily, sans('500').fontFamily);
  }
});

test('Button defaults to the primary variant and exposes its label to accessibility', () => {
  const button = touchable(Button({ label: 'Bağlan', onPress() {} }));
  assert.equal(flatten(button.props.style).backgroundColor, theme.colors.primary);
  assert.equal(button.props.accessibilityRole, 'button');
  assert.equal(button.props.accessibilityLabel, 'Bağlan');
  assert.equal(button.props.disabled, false);
  assert.equal(touchable(Button({ label: 'Bağlan', accessibilityLabel: 'Sunucuya bağlan', onPress() {} })).props.accessibilityLabel, 'Sunucuya bağlan');
});

test('Button forwards press, dims when disabled, and lets the caller place it without restyling it', () => {
  let pressed = 0;
  const on = touchable(Button({ label: 'Ekle', onPress: () => { pressed += 1; }, style: { flex: 1 } }));
  on.props.onPress();
  assert.equal(pressed, 1);
  assert.equal(flatten(on.props.style).flex, 1);
  assert.equal(flatten(on.props.style).opacity, undefined);
  const off = touchable(Button({ label: 'Ekle', disabled: true, onPress() {} }));
  assert.equal(off.props.disabled, true);
  assert.equal(flatten(off.props.style).opacity, 0.4);
  assert.equal(off.props.accessibilityState.disabled, true);
});

test('Button renders an icon before its label', () => {
  const root = Button({ label: 'Sil', icon: { type: 'Icon', props: { name: 'Trash2' } }, onPress() {} });
  assert.deepEqual(nodes(root).filter((n) => n.type === 'Icon' || n.type === 'Text').map((n) => n.type), ['Icon', 'Text']);
});

test('IconButton is a rounded square (radius.lg) of 40 points, which needs no wider touch area', () => {
  const root = IconButton({ icon: 'Plus', label: 'Yeni', onPress() {} });
  const button = touchable(root);
  const style = flatten(button.props.style);
  assert.equal(style.width, 40);
  assert.equal(style.height, 40);
  assert.equal(style.borderRadius, theme.radius.lg);
  assert.equal(nodes(root).find((n) => n.type === 'Icon')!.props.size, 22);
  assert.deepEqual(plain(button.props.hitSlop), { top: 0, bottom: 0, left: 0, right: 0 });
});

test('IconButton is round only with shape="circle" (send, stop, avatar)', () => {
  const rounded = flatten(touchable(IconButton({ icon: 'Plus', label: 'a', size: 36, onPress() {} })).props.style);
  assert.equal(rounded.borderRadius, theme.radius.lg);
  const circle = touchable(IconButton({ icon: 'ArrowUp', label: 'Gönder', variant: 'primary', shape: 'circle', size: 36, onPress() {} }));
  assert.equal(flatten(circle.props.style).borderRadius, 18);
  assert.equal(flatten(circle.props.style).backgroundColor, theme.colors.primary);
  assert.deepEqual(plain(circle.props.hitSlop), { top: 2, bottom: 2, left: 2, right: 2 });
});

test('IconButton keeps its resting/selected colors and disabled dimming', () => {
  const off = touchable(IconButton({ icon: 'ListChecks', label: 'Plan', variant: 'plain', active: false, onPress() {} }));
  assert.equal(flatten(off.props.style).backgroundColor, 'transparent');
  const on = touchable(IconButton({ icon: 'ListChecks', label: 'Plan', variant: 'plain', active: true, onPress() {} }));
  assert.equal(flatten(on.props.style).backgroundColor, theme.colors.pickerSelected);
  assert.equal(on.props.accessibilityState.selected, true);
  const disabled = touchable(IconButton({ icon: 'Plus', label: 'a', disabled: true, onPress() {} }));
  assert.equal(flatten(disabled.props.style).opacity, 0.4);
  assert.equal(disabled.props.disabled, true);
});

function fieldHarness() {
  const slots: unknown[] = [];
  let cursor = 0;
  const useState = (initial: unknown) => {
    const index = cursor++;
    if (!(index in slots)) slots[index] = initial;
    return [slots[index], (value: unknown) => { slots[index] = value; }];
  };
  const { Field } = load('Field.tsx', { react: { useState } });
  return (props: Record<string, unknown> = {}) => {
    cursor = 0;
    return nodes(Field({ label: 'Sunucu', value: '', ...props })).find((n) => n.type === 'TextInput')!;
  };
}

test('Field border turns ring-colored on focus and goes back on blur', () => {
  const render = fieldHarness();
  assert.equal(flatten(render().props.style).borderColor, 'transparent');
  render().props.onFocus({});
  assert.equal(flatten(render().props.style).borderColor, theme.colors.ring);
  render().props.onBlur({});
  assert.equal(flatten(render().props.style).borderColor, 'transparent');
});

test('Field still calls the caller\'s focus and blur handlers', () => {
  const render = fieldHarness();
  const events: string[] = [];
  const props = { onFocus: () => events.push('focus'), onBlur: () => events.push('blur') };
  render(props).props.onFocus({});
  render(props).props.onBlur({});
  assert.deepEqual(events, ['focus', 'blur']);
});

test('Field is radius.lg and 52 tall, and a caller style can still override the height', () => {
  const render = fieldHarness();
  const style = flatten(render().props.style);
  assert.equal(style.borderRadius, theme.radius.lg);
  assert.equal(style.minHeight, 52);
  assert.equal(flatten(render({ style: { minHeight: 140 } }).props.style).minHeight, 140);
  assert.equal(flatten(render({ style: { minHeight: 140 } }).props.style).borderColor, 'transparent');
});

test('Field says what is wrong with it below, and its edge turns red', () => {
  const { Field } = load('Field.tsx', { react: { useState: (value: unknown) => [value, () => {}] } });
  const all = nodes(Field({ label: 'Kod', value: '', error: 'Kod geçersiz' }));
  assert.equal(flatten(all.find((n) => n.type === 'TextInput')!.props.style).borderColor, theme.colors.error);
  assert.equal(all.find((n) => n.props.accessibilityRole === 'alert')!.props.children, 'Kod geçersiz');
});
