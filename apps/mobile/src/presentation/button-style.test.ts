import assert from 'node:assert/strict';
import test from 'node:test';
import {
  ICON_BOX, ICON_RATIO, MIN_TOUCH, buttonMetrics, fieldBorderColor, fieldMetrics, iconBoxRadius, iconGlyphSize, touchSlop,
  variantLooks, withAlpha, type ButtonVariant,
} from './button-style.ts';
import { colors, radius, typography } from './theme.ts';

// Desktop apps/dashboard-v2/src/components/ui/button.tsx:10-20 (variants), :7 (text-sm font-medium rounded-lg),
// mobile in the dark scheme so the `dark:` variants apply.
test('withAlpha turns a hex token into the rgba of its /NN utility', () => {
  assert.equal(withAlpha('#ff5c5c', 0.2), 'rgba(255,92,92,0.2)');
  assert.equal(withAlpha('#26272b', 0.3), 'rgba(38,39,43,0.3)');
});

test('variants follow the desktop button: default, outline, secondary, ghost, destructive', () => {
  assert.deepEqual(Object.keys(variantLooks), ['default', 'outline', 'secondary', 'ghost', 'destructive'] satisfies ButtonVariant[]);
  assert.deepEqual(variantLooks.default, { backgroundColor: colors.primary, borderColor: 'transparent', color: colors.primaryForeground });
  assert.deepEqual(variantLooks.outline, { backgroundColor: 'rgba(58,58,60,0.3)', borderColor: colors.input, color: colors.foreground });
  assert.deepEqual(variantLooks.secondary, { backgroundColor: colors.secondary, borderColor: 'transparent', color: colors.secondaryForeground });
  assert.deepEqual(variantLooks.ghost, { backgroundColor: 'transparent', borderColor: 'transparent', color: colors.foreground });
});

test('destructive is a tinted background with destructive text, not a solid red block', () => {
  assert.deepEqual(variantLooks.destructive, { backgroundColor: 'rgba(255,92,92,0.2)', borderColor: 'transparent', color: colors.destructive });
  assert.notEqual(variantLooks.destructive.backgroundColor, colors.destructive);
});

test('text button: 14px, radius.lg, 1px border, at least 40 tall, half opacity when disabled', () => {
  assert.equal(buttonMetrics.fontSize, 14);
  assert.equal(buttonMetrics.fontSize, typography.fontSize.base);
  assert.equal(buttonMetrics.borderRadius, radius.lg);
  assert.equal(buttonMetrics.borderWidth, 1);
  assert.ok(buttonMetrics.minHeight >= MIN_TOUCH);
  assert.equal(buttonMetrics.disabledOpacity, 0.5);
  assert.ok(buttonMetrics.lineHeight >= buttonMetrics.fontSize);
});

test('icon button: rounded square by default, circle only when asked, glyph half of the box', () => {
  assert.equal(ICON_BOX, 32);
  assert.equal(iconBoxRadius('rounded', 32), radius.lg);
  assert.equal(iconBoxRadius('rounded', 40), radius.lg);
  assert.equal(iconBoxRadius('circle', 36), 18);
  assert.equal(ICON_RATIO, 0.5);
  assert.equal(iconGlyphSize(32), 16);
  assert.equal(iconGlyphSize(36), 18);
  assert.equal(iconGlyphSize(40), 20);
});

test('hitSlop widens every icon box to at least 40 and adds nothing where it already is', () => {
  assert.equal(touchSlop(32), 4);
  assert.equal(touchSlop(36), 2);
  assert.equal(touchSlop(40), 0);
  assert.equal(touchSlop(48), 0);
  assert.equal(touchSlop(29), 6);
  for (const size of [24, 28, 29, 32, 33, 36, 39, 40, 44]) assert.ok(size + 2 * touchSlop(size) >= MIN_TOUCH, `size ${size}`);
});

// Desktop ui/input.tsx:10: rounded-lg border-input, focus-visible:border-ring.
test('field: radius.lg, 40-44 tall, ring-colored border only while focused', () => {
  assert.equal(fieldMetrics.borderRadius, radius.lg);
  assert.ok(fieldMetrics.minHeight >= 40 && fieldMetrics.minHeight <= 44);
  assert.equal(fieldBorderColor(true), colors.ring);
  assert.equal(fieldBorderColor(false), colors.pickerBorder);
  assert.notEqual(fieldBorderColor(true), fieldBorderColor(false));
});
