import { colors, faded, radius } from './theme.ts';

// Pure style tables for components/Button.tsx and components/IconButton.tsx, kept free of React Native so
// node --test can check them (button-style.test.ts). The variants are the desktop's (ui/button.tsx), the shapes the phone's.

export type ButtonVariant = 'default' | 'outline' | 'secondary' | 'ghost' | 'destructive';

export const MIN_TOUCH = 40;

export interface VariantLook { backgroundColor: string; borderColor: string; color: string }

export const variantLooks: Record<ButtonVariant, VariantLook> = {
  // :11 bg-primary text-primary-foreground
  default: { backgroundColor: colors.primary, borderColor: 'transparent', color: colors.primaryForeground },
  outline: { backgroundColor: colors.card, borderColor: colors.border, color: colors.foreground },
  // :15 bg-secondary text-secondary-foreground
  secondary: { backgroundColor: colors.secondary, borderColor: 'transparent', color: colors.secondaryForeground },
  // :17 resting is transparent (only hover paints bg-muted)
  ghost: { backgroundColor: 'transparent', borderColor: 'transparent', color: colors.foreground },
  // :19 bg-destructive/10 text-destructive; dark:bg-destructive/20
  destructive: { backgroundColor: faded('destructive', 0.12), borderColor: 'transparent', color: colors.destructive },
};

// The phone's own shape (Penpot "Düğmeler"): a 48 tall pill.
export const buttonMetrics = {
  minHeight: 48,
  paddingHorizontal: 18,
  gap: 8,
  borderRadius: 24,
  borderWidth: 1,
  fontSize: 16,
  lineHeight: 22,
  disabledOpacity: 0.4,
} as const;

export type IconShape = 'rounded' | 'circle';

export const ICON_RATIO = 0.55;
export const ICON_BOX = 40;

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

export const fieldMetrics = {
  minHeight: 52,
  paddingHorizontal: 16,
  borderRadius: radius.lg,
  restBorder: 'transparent',
  focusBorder: colors.ring,
} as const;

export function fieldBorderColor(focused: boolean): string {
  return focused ? fieldMetrics.focusBorder : fieldMetrics.restBorder;
}
