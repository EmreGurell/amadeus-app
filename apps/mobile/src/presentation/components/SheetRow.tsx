import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';

// One option row of a sheet: label, optional muted detail, optional check.
export function SheetRow({ label, detail, selected = false, chevron = false, onPress }: {
  label: string; detail?: string; selected?: boolean; chevron?: boolean;
  // Without it the row is plain information (the read-only approval mode line).
  onPress?: () => void;
}) {
  const content = <>
    <View style={styles.text}>
      <Text numberOfLines={1} style={styles.label}>{label}</Text>
      {detail ? <Text numberOfLines={2} style={styles.detail}>{detail}</Text> : null}
    </View>
    {selected && <Icon name="Check" size={18} color={colors.foreground} strokeWidth={2} />}
    {chevron && <Icon name="ChevronRight" size={18} color={colors.textDim} strokeWidth={2} />}
  </>;
  return onPress
    ? <TouchableOpacity accessibilityRole="button" accessibilityState={{ selected }} style={styles.row} onPress={onPress}>{content}</TouchableOpacity>
    : <View style={styles.row}>{content}</View>;
}

const styles = StyleSheet.create({
  row: { minHeight: 52, flexDirection: 'row', alignItems: 'center', gap: spacing.md, paddingVertical: spacing.sm },
  text: { flex: 1, gap: 2 },
  label: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.md },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
