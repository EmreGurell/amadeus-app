import { useState } from 'react';
import { StyleSheet, Text, TextInput, View } from 'react-native';
import { fieldBorderColor, fieldMetrics } from '../button-style.ts';
import { colors, spacing, typography } from '../theme.ts';
import { font } from '../font.ts';

// A quiet filled box under its name; `error` stands right below it, in red like its border.
export function Field(props: React.ComponentProps<typeof TextInput> & { label: string; error?: string }) {
  const { label, error, style, onFocus, onBlur, ...input } = props;
  const [focused, setFocused] = useState(false);
  return <View style={styles.field}>
    <Text style={styles.label}>{label}</Text>
    <TextInput selectionColor={colors.foreground} {...input} placeholderTextColor={colors.placeholder}
      onFocus={(event) => { setFocused(true); onFocus?.(event); }}
      onBlur={(event) => { setFocused(false); onBlur?.(event); }}
      style={[styles.input, { borderColor: error ? colors.error : fieldBorderColor(focused) }, style]} />
    {error ? <Text accessibilityRole="alert" style={styles.error}>{error}</Text> : null}
  </View>;
}

const styles = StyleSheet.create({
  field: { gap: 7 },
  label: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  input: {
    color: colors.foreground, backgroundColor: colors.surface, borderWidth: 1, minHeight: fieldMetrics.minHeight,
    borderRadius: fieldMetrics.borderRadius, paddingHorizontal: fieldMetrics.paddingHorizontal,
    paddingVertical: spacing.md, fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
});
