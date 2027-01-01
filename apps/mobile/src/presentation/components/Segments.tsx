import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';

// A choice between a few things, one of them always on.
export function Segments<T extends string>({ label, value, options, onChange }: {
  label: string; value: T; options: readonly { id: T; label: string }[]; onChange: (id: T) => void;
}) {
  return <View accessibilityRole="radiogroup" style={styles.track}>
    {options.map((option) => <TouchableOpacity key={option.id} accessibilityRole="radio" accessibilityLabel={`${label}: ${option.label}`}
      accessibilityState={{ checked: option.id === value }} activeOpacity={0.7} onPress={() => onChange(option.id)}
      style={[styles.option, option.id === value && styles.selected]}>
      <Text numberOfLines={1} style={[styles.text, option.id === value && styles.selectedText]}>{option.label}</Text>
    </TouchableOpacity>)}
  </View>;
}

const styles = StyleSheet.create({
  track: { flexDirection: 'row', borderRadius: 24, padding: 4, backgroundColor: colors.surface },
  option: { flex: 1, minHeight: 40, borderRadius: 20, paddingHorizontal: spacing.md, alignItems: 'center', justifyContent: 'center' },
  selected: { backgroundColor: colors.pickerSelected },
  text: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  selectedText: { color: colors.foreground, ...sans(typography.fontWeight.medium) },
});
