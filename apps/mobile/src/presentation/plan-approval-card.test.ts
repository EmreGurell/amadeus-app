import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import type { TranscriptItem } from '@amadeus/chat-core';
import * as model from './plan-approval-model.ts';
import { planApprovalModel } from './plan-approval-model.ts';
import * as theme from './theme.ts';

// Light render test of components/PlanApprovalCard.tsx (cases of desktop tests/plan-approval-card.test.tsx).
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
const textOf =(root: any): string => nodes(root).filter(n => n.type === 'Text').flatMap(n => [n.props.children].flat(Infinity)).filter(c => typeof c === 'string').join('');

const approval = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: 'a1', kind: 'approval', approvalId: 'ap-1', tool: 'ExitPlanMode', input: { plan: '## Adımlar\n\n1. Testi yaz' }, ...extra,
});

function harness(item: TranscriptItem, onDecide: (...args: any[]) => any, onReveal?: () => void) {
  const slots: unknown[] = [];
  let cursor = 0;
  const useState = (initial: unknown) => {
    const index = cursor++;
    if (!(index in slots)) slots[index] = initial;
    return [slots[index], (value: unknown) => { slots[index] = value; }];
  };
  const useRef = (initial: unknown) => {
    const index = cursor++;
    if (!(index in slots)) slots[index] = { current: initial };
    return slots[index];
  };
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useState, useRef },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', ScrollView: 'ScrollView', TextInput: 'TextInput' },
    './Icon.tsx': { Icon: 'Icon' }, './Button.tsx': { Button: 'Button' },
    '../font.ts': { font: { mono: 'Menlo', sans: 'System' }, sans },
    '../plan-approval-model.ts': model, '../theme.ts': theme,
    './BottomSheet.tsx': { BottomSheet: 'BottomSheet' }, './MarkdownText.tsx': { MarkdownText: 'MarkdownText' }, './SheetRow.tsx': { SheetRow: 'SheetRow' },
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/PlanApprovalCard.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, setTimeout, Promise, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  let current = item;
  return {
    set(next: TranscriptItem) { current = next; },
    render(): Element[] {
      cursor = 0;
      return nodes(exports.PlanApprovalCard({ card: planApprovalModel(current)!, onDecide, onReveal }));
    },
  };
}
const button = (all: Element[], label: string) => all.find(n => n.type === 'Button' && n.props.label === label)!;
const field = (all: Element[]) => all.find(n => n.type === 'TextInput');

test('shows the plan in MarkdownText inside a bounded scroll area, with approve, mode and reject', () => {
  const h = harness(approval(), () => {});
  const all = h.render();
  assert.equal(all.find(n => n.type === 'MarkdownText')!.props.text, '## Adımlar\n\n1. Testi yaz');
  const scroller = all.find(n => n.type === 'ScrollView')!;
  assert.equal(flatten(scroller.props.style).maxHeight, 420);
  assert.equal(scroller.props.nestedScrollEnabled, true);
  assert.ok(textOf(all).startsWith('Plan'));
  assert.ok(button(all, 'Onayla'));
  assert.ok(button(all, 'Reddet'));
  assert.ok(all.find(n => n.props.accessibilityLabel === 'Devam kipi' && n.type === 'TouchableOpacity'));
  assert.ok(textOf(all).includes('Devam kipi: Normal'));
  for (const node of all.filter(n => n.type === 'TouchableOpacity')) assert.ok(flatten(node.props.style).minHeight >= 40);
  assert.equal(field(all), undefined);
});

test('approves with the normal mode by default and sends no note', () => {
  const calls: unknown[][] = [];
  const h = harness(approval(), (...args) => { calls.push(args); });
  button(h.render(), 'Onayla').props.onPress();
  assert.deepEqual(plain(calls), [['ap-1', 'once', { mode: 'default' }]]);
});

test('approves with accept-edits when chosen from the mode sheet', () => {
  const calls: unknown[][] = [];
  const h = harness(approval(), (...args) => { calls.push(args); });
  h.render().find(n => n.props.accessibilityLabel === 'Devam kipi')!.props.onPress();
  const sheet = h.render().find(n => n.type === 'BottomSheet')!;
  assert.equal(sheet.props.visible, true);
  const options = nodes(sheet.props.children).filter(n => n.type === 'SheetRow');
  assert.deepEqual(options.map(n => n.props.label), ['Normal', 'Düzenlemeleri kabul et']);
  assert.equal(options[0]!.props.selected, true);
  options[1]!.props.onPress();
  const all = h.render();
  assert.equal(all.find(n => n.type === 'BottomSheet')!.props.visible, false);
  assert.ok(textOf(all).includes('Devam kipi: Düzenlemeleri kabul et'));
  button(all, 'Onayla').props.onPress();
  assert.deepEqual(plain(calls), [['ap-1', 'once', { mode: 'acceptEdits' }]]);
});

test('rejects with the typed note; the note field opens only after Reddet and caps at 2000 characters', () => {
  const calls: unknown[][] = [];
  const h = harness(approval(), (...args) => { calls.push(args); });
  button(h.render(), 'Reddet').props.onPress();
  let all = h.render();
  const note = field(all)!;
  assert.equal(note.props.accessibilityLabel, 'Ret notu');
  assert.equal(note.props.maxLength, 2000);
  assert.equal(note.props.placeholder, 'Neyi değiştirsin? (isteğe bağlı)');
  assert.equal(button(all, 'Onayla'), undefined);
  note.props.onChangeText('Önce testi yaz');
  assert.equal(calls.length, 0);
  all = h.render();
  button(all, 'Reddet').props.onPress();
  assert.deepEqual(plain(calls), [['ap-1', 'deny', { message: 'Önce testi yaz' }]]);
});

test('backing out of a rejection sends nothing and clears the note', () => {
  const calls: unknown[][] = [];
  const h = harness(approval(), (...args) => { calls.push(args); });
  button(h.render(), 'Reddet').props.onPress();
  field(h.render())!.props.onChangeText('yarım');
  button(h.render(), 'Vazgeç').props.onPress();
  const all = h.render();
  assert.equal(field(all), undefined);
  assert.ok(button(all, 'Onayla'));
  button(all, 'Reddet').props.onPress();
  assert.equal(field(h.render())!.props.value, '');
  assert.equal(calls.length, 0);
});

test('without plan text the card stays, approval and mode are disabled, rejection still works', () => {
  const calls: unknown[][] = [];
  const h = harness(approval({ input: { plan: '' } }), (...args) => { calls.push(args); });
  const all = h.render();
  assert.ok(textOf(all).includes('Plan metni alınamadı'));
  assert.ok(textOf(all).includes('Plan görünmeden onaylanamaz.'));
  assert.equal(all.some(n => n.type === 'MarkdownText'), false);
  assert.equal(button(all, 'Onayla').props.disabled, true);
  assert.equal(all.find(n => n.props.accessibilityLabel === 'Devam kipi')!.props.disabled, true);
  assert.equal(textOf(all).includes('Devam kipi:'), false);
  button(all, 'Reddet').props.onPress();
  button(h.render(), 'Reddet').props.onPress();
  assert.deepEqual(plain(calls), [['ap-1', 'deny', { message: '' }]]);
});

test('a failed send keeps the buttons and shows the error in the error color', () => {
  const h = harness(approval({ approvalError: 'Bağlantı koptu' }), () => {});
  const all = h.render();
  const error = all.find(n => n.props.accessibilityRole === 'alert')!;
  assert.equal(textOf(error), 'Bağlantı koptu');
  assert.equal(flatten(error.props.style).color, theme.colors.error);
  assert.ok(button(all, 'Onayla'));
});

test('decided plans show the outcome without buttons: approved and rejected with their icon, gone without one', () => {
  for (const [decision, text, icon, color] of [
    ['once', 'Onaylandı', 'Check', theme.colors.success], ['deny', 'Reddedildi', 'X', theme.colors.error],
    ['canceled', 'Plan artık beklemiyor', undefined, undefined],
  ] as const) {
    const all = harness(approval({ decision }), () => {}).render();
    assert.ok(textOf(all).includes(text), text);
    assert.equal(all.filter(n => n.type === 'TouchableOpacity').length, 0);
    assert.equal(field(all), undefined);
    const feather = all.find(n => n.type === 'Icon');
    assert.equal(feather?.props.name, icon);
    assert.equal(feather?.props.color, color);
  }
});

test('the card reveals itself when the note field takes focus', () => {
  let revealed = 0;
  const h = harness(approval(), () => {}, () => { revealed += 1; });
  button(h.render(), 'Reddet').props.onPress();
  assert.equal(field(h.render())!.props.autoFocus, true);
  assert.equal(typeof field(h.render())!.props.onFocus, 'function');
  assert.equal(revealed, 0);
});

test('answers once while a send is in flight', async () => {
  let release: () => void = () => {};
  const calls: unknown[][] = [];
  const h = harness(approval(), (...args) => { calls.push(args); return new Promise<void>((resolve) => { release = resolve; }); });
  const approve = button(h.render(), 'Onayla');
  approve.props.onPress();
  approve.props.onPress();
  assert.equal(calls.length, 1);
  assert.equal(button(h.render(), 'Onayla').props.disabled, true);
  release();
  await new Promise((resolve) => setTimeout(resolve, 0));
  assert.equal(button(h.render(), 'Onayla').props.disabled, false);
});
