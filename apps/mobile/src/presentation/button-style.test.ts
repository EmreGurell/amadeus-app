import assert from 'node:assert/strict';
import test from 'node:test';
import {
  ICON_BOX, ICON_RATIO, MIN_TOUCH, buttonMetrics, fieldBorderColor, fieldMetrics, iconBoxRadius, iconGlyphSize, touchSlop,
  variantLooks, type ButtonVariant,
} from './button-style.ts';
import { colors, faded, radius } from './theme.ts';

// The desktop's variants (ui/button.tsx) in the phone's own shape (Penpot "Düğmeler").
test('variants follow the desktop button: default, outline, secondary, ghost, destructive', () => {
  assert.deepEqual(Object.keys(variantLooks), ['default', 'outline', 'secondary', 'ghost', 'destructive'] satisfies ButtonVariant[]);
  assert.deepEqual(variantLooks.default, { backgroundColor: colors.primary, borderColor: 'transparent', color: colors.primaryForeground });
  assert.deepEqual(variantLooks.outline, { backgroundColor: colors.card, borderColor: colors.border, color: colors.foreground });
  assert.deepEqual(variantLooks.secondary, { backgroundColor: colors.secondary, borderColor: 'transparent', color: colors.secondaryForeground });
  assert.deepEqual(variantLooks.ghost, { backgroundColor: 'transparent', borderColor: 'transparent', color: colors.foreground });
});

test('destructive is a tinted background with destructive text, not a solid red block', () => {
  assert.deepEqual(variantLooks.destructive, { backgroundColor: faded('destructive', 0.12), borderColor: 'transparent', color: colors.destructive });
  assert.notEqual(variantLooks.destructive.backgroundColor, colors.destructive);
});

test('text button: a 48 tall pill, 16px, faded when disabled', () => {
  assert.equal(buttonMetrics.fontSize, 16);
  assert.equal(buttonMetrics.borderRadius, buttonMetrics.minHeight / 2);
  assert.equal(buttonMetrics.borderWidth, 1);
  assert.ok(buttonMetrics.minHeight >= MIN_TOUCH);
  assert.equal(buttonMetrics.disabledOpacity, 0.4);
  assert.ok(buttonMetrics.lineHeight >= buttonMetrics.fontSize);
});

test('icon button: rounded square by default, circle only when asked, glyph a little over half of the box', () => {
  assert.equal(ICON_BOX, 40);
  assert.equal(iconBoxRadius('rounded', 32), radius.lg);
  assert.equal(iconBoxRadius('rounded', 40), radius.lg);
  assert.equal(iconBoxRadius('circle', 36), 18);
  assert.equal(ICON_RATIO, 0.55);
  assert.equal(iconGlyphSize(36), 20);
  assert.equal(iconGlyphSize(40), 22);
});

test('hitSlop widens every icon box to at least 40 and adds nothing where it already is', () => {
  assert.equal(touchSlop(32), 4);
  assert.equal(touchSlop(36), 2);
  assert.equal(touchSlop(40), 0);
  assert.equal(touchSlop(48), 0);
  assert.equal(touchSlop(29), 6);
  for (const size of [24, 28, 29, 32, 33, 36, 39, 40, 44]) assert.ok(size + 2 * touchSlop(size) >= MIN_TOUCH, `size ${size}`);
});

test('field: radius.lg, 52 tall, an edge only while focused', () => {
  assert.equal(fieldMetrics.borderRadius, radius.lg);
  assert.equal(fieldMetrics.minHeight, 52);
  assert.equal(fieldBorderColor(true), colors.ring);
  assert.equal(fieldBorderColor(false), 'transparent');
  assert.notEqual(fieldBorderColor(true), fieldBorderColor(false));
});
