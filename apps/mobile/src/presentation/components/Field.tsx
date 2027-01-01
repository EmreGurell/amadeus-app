import { useState } from 'react';
import { StyleSheet, Text, TextInput, View } from 'react-native';
import { fieldBorderColor, fieldMetrics } from '../button-style.ts';
import { colors, spacing, typography } from '../theme.ts';
import { font, sans } from '../font.ts';

// Desktop ui/input.tsx:10: rounded-lg, and focus-visible:border-ring paints the border when focused.
// (The 3px ring/50 halo around it has no React Native counterpart; the ring-colored border carries the focus.)
export function Field(props: React.ComponentProps<typeof TextInput> & { label: string }) {
  const { label, style, onFocus, onBlur, ...input } = props;
  const [focused, setFocused] = useState(false);
  return <View style={styles.field}>
    <Text style={styles.label}>{label}</Text>
    <TextInput selectionColor={colors.foreground} {...input} placeholderTextColor={colors.placeholder}
      onFocus={(event) => { setFocused(true); onFocus?.(event); }}
      onBlur={(event) => { setFocused(false); onBlur?.(event); }}
      style={[styles.input, { borderColor: fieldBorderColor(focused) }, style]} />
  </View>;
}

const styles = StyleSheet.create({
  field: { gap: spacing.sm },
  label: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
  input: {
    color: colors.foreground, backgroundColor: colors.pickerInput, borderWidth: 1, minHeight: fieldMetrics.minHeight,
    borderRadius: fieldMetrics.borderRadius, paddingHorizontal: fieldMetrics.paddingHorizontal,
    paddingVertical: spacing.md, fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
});
