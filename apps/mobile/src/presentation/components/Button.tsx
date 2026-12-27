import type { ReactNode } from 'react';
import { StyleSheet, Text, TouchableOpacity, type StyleProp, type ViewStyle } from 'react-native';
import { buttonMetrics, variantLooks, type ButtonVariant } from '../button-style.ts';
import { sans } from '../font.ts';
import { typography } from '../theme.ts';

// Text button, one shape for every action. Mirrors desktop apps/dashboard-v2/src/components/ui/button.tsx:
// - variants :11-19 default, outline, secondary, ghost, destructive (colors in button-style.ts variantLooks, from
//   theme tokens; `link` :20 is not ported, no mobile caller);
// - :7 text-sm font-medium (14px, 500), rounded-lg (radius.lg), border 1, disabled:opacity-50;
// - :24 size `default` px-2.5 gap-1.5. Deliberate deviation: desktop h-8 (32) becomes a 40 minimum height for a thumb.
// `icon` renders before the label (desktop gap-1.5). `style` is for layout only (flex, margin, alignSelf).
export function Button({ label, onPress, variant = 'default', disabled = false, icon, accessibilityLabel, style }: {
  label: string;
  onPress: () => void;
  variant?: ButtonVariant;
  disabled?: boolean;
  icon?: ReactNode;
  accessibilityLabel?: string;
  style?: StyleProp<ViewStyle>;
}) {
  const look = variantLooks[variant];
  return <TouchableOpacity
    accessibilityRole="button" accessibilityLabel={accessibilityLabel ?? label} accessibilityState={{ disabled }}
    disabled={disabled} onPress={onPress} activeOpacity={0.7}
    style={[styles.base, { backgroundColor: look.backgroundColor, borderColor: look.borderColor }, disabled && styles.disabled, style]}
  >
    {icon}
    <Text style={[styles.label, { color: look.color }]}>{label}</Text>
  </TouchableOpacity>;
}

const styles = StyleSheet.create({
  base: {
    flexDirection: 'row', alignItems: 'center', justifyContent: 'center', minHeight: buttonMetrics.minHeight,
    paddingHorizontal: buttonMetrics.paddingHorizontal, gap: buttonMetrics.gap, borderRadius: buttonMetrics.borderRadius,
    borderWidth: buttonMetrics.borderWidth,
  },
  disabled: { opacity: buttonMetrics.disabledOpacity },
  label: { ...sans(typography.fontWeight.medium), fontSize: buttonMetrics.fontSize, lineHeight: buttonMetrics.lineHeight },
});
