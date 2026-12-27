import { colors, radius, spacing, typography } from './theme.ts';

// Pure style tables for components/Button.tsx and components/IconButton.tsx, kept free of React Native so
// node --test can check them (button-style.test.ts).
// Source: apps/dashboard-v2/src/components/ui/button.tsx (variants :10-20, sizes :22-34). Mobile is the dark scheme,
// so the `dark:` variants win where desktop has them.

export type ButtonVariant = 'default' | 'outline' | 'secondary' | 'ghost' | 'destructive';

export const MIN_TOUCH = 40;

// "#rrggbb" + alpha 0..1 -> rgba(), the same as tailwind's `bg-token/NN`.
export function withAlpha(hex: string, alpha: number): string {
  const value = hex.replace('#', '');
  const channel = (start: number) => parseInt(value.slice(start, start + 2), 16);
  return `rgba(${channel(0)},${channel(2)},${channel(4)},${alpha})`;
}

export interface VariantLook { backgroundColor: string; borderColor: string; color: string }

export const variantLooks: Record<ButtonVariant, VariantLook> = {
  // :11 bg-primary text-primary-foreground
  default: { backgroundColor: colors.primary, borderColor: 'transparent', color: colors.primaryForeground },
  // :13 border-border bg-background; dark:border-input dark:bg-input/30
  outline: { backgroundColor: withAlpha(colors.input, 0.3), borderColor: colors.input, color: colors.foreground },
  // :15 bg-secondary text-secondary-foreground
  secondary: { backgroundColor: colors.secondary, borderColor: 'transparent', color: colors.secondaryForeground },
  // :17 resting is transparent (only hover paints bg-muted)
  ghost: { backgroundColor: 'transparent', borderColor: 'transparent', color: colors.foreground },
  // :19 bg-destructive/10 text-destructive; dark:bg-destructive/20
  destructive: { backgroundColor: withAlpha(colors.destructive, 0.2), borderColor: 'transparent', color: colors.destructive },
};

// button.tsx:7 `text-sm font-medium` (14px, 500), `rounded-lg` (--radius 0.625rem = 10 = radius.lg), border 1
// transparent; :24 size `default` is h-8 gap-1.5 px-2.5.
// Deliberate deviation: desktop h-8 is 32 tall; a thumb needs MIN_TOUCH, so the mobile button is 40 (desktop `lg`
// h-9 is still under it). Sizes xs/sm/lg are not ported: no mobile caller needs them yet.
export const buttonMetrics = {
  minHeight: MIN_TOUCH,
  // px-2.5
  paddingHorizontal: 10,
  // gap-1.5
  gap: 6,
  borderRadius: radius.lg,
  borderWidth: 1,
  fontSize: typography.fontSize.base,
  lineHeight: typography.lineHeight.base,
  // button.tsx:7 disabled:opacity-50
  disabledOpacity: 0.5,
} as const;

export type IconShape = 'rounded' | 'circle';

// button.tsx:7 [&_svg]:size-4 inside the h-8 `icon` button: glyph is half the box.
export const ICON_RATIO = 0.5;
// Desktop `icon` size (button.tsx:28 size-8).
export const ICON_BOX = 32;

// Rounded square (radius.lg, like every desktop icon button); a circle only where desktop uses rounded-full
// (the composer send/stop button, chat-screen.tsx:152 size-9 rounded-full; the sidebar avatar, app-sidebar.tsx:557).
export function iconBoxRadius(shape: IconShape, size: number): number {
  return shape === 'circle' ? size / 2 : radius.lg;
}

export function iconGlyphSize(size: number): number {
  return Math.round(size * ICON_RATIO);
}

// Per-side hitSlop that brings a visual box up to the minimum touch target without changing layout.
export function touchSlop(size: number): number {
  return Math.max(0, Math.ceil((MIN_TOUCH - size) / 2));
}

// Field: the input's focused border is the desktop focus-visible:border-ring (input.tsx:10). The resting border stays
// the mobile pickerBorder it had before (desktop border-input is one step lighter; not part of this change).
export const fieldMetrics = {
  minHeight: 44,
  paddingHorizontal: spacing.md,
  borderRadius: radius.lg,
  restBorder: colors.pickerBorder,
  focusBorder: colors.ring,
} as const;

export function fieldBorderColor(focused: boolean): string {
  return focused ? fieldMetrics.focusBorder : fieldMetrics.restBorder;
}
