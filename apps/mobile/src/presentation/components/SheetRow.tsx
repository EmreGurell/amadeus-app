import { Children, Fragment, type ReactNode } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';

/** Rows that belong together: one soft pane with a line between them (Penpot "Kart"). */
export function SheetGroup({ children }: { children: ReactNode }) {
  const rows = Children.toArray(children);
  if (rows.length === 0) return null;
  return <View style={styles.group}>{rows.map((row, index) => <Fragment key={index}>{index > 0 && <View style={styles.line} />}{row}</Fragment>)}</View>;
}

// One row: an optional icon, its words, a muted second line, and on the right a value, a check or the way further.
export function SheetRow({ label, detail, detailLines = 2, value, icon, leading, trailing, selected = false, chevron = false, danger = false, disabled = false, onPress, onLongPress }: {
  label: string; detail?: string; detailLines?: number; value?: string; icon?: IconName; leading?: ReactNode; trailing?: ReactNode; selected?: boolean; chevron?: boolean; danger?: boolean; disabled?: boolean;
  // Without it the row is plain information (the read-only approval mode line).
  onPress?: () => void;
  // `y`: where on the window the finger is.
  onLongPress?: (y: number) => void;
}) {
  const content = <>
    {leading ?? (icon && <Icon name={icon} size={22} color={danger ? colors.destructive : colors.foreground} />)}
    <View style={styles.text}>
      <Text numberOfLines={1} style={[styles.label, danger && styles.danger]}>{label}</Text>
      {detail ? <Text numberOfLines={detailLines} style={styles.detail}>{detail}</Text> : null}
    </View>
    {value ? <Text numberOfLines={1} style={styles.value}>{value}</Text> : null}
    {trailing}
    {selected && <Icon name="Check" size={22} color={colors.foreground} />}
    {chevron && <Icon name="ChevronRight" size={18} color={colors.mutedForeground} />}
  </>;
  return onPress
    ? <TouchableOpacity accessibilityRole="button" accessibilityState={{ selected, disabled }} disabled={disabled}
      // What is inside a row cannot be reached by VoiceOver on its own; its menu can.
      accessibilityActions={onLongPress ? [{ name: 'longpress', label: 'Seçenekler' }] : undefined} onAccessibilityAction={onLongPress && (() => onLongPress(120))} style={[styles.row, disabled && styles.off]} onPress={onPress} onLongPress={onLongPress && ((event) => onLongPress(event.nativeEvent.pageY))}>{content}</TouchableOpacity>
    : <View style={styles.row}>{content}</View>;
}

const styles = StyleSheet.create({
  group: { backgroundColor: colors.surface, borderRadius: radius['2xl'], paddingHorizontal: 18, paddingVertical: 2 },
  line: { height: StyleSheet.hairlineWidth, backgroundColor: colors.input },
  row: { minHeight: 50, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  off: { opacity: 0.45 },
  text: { flex: 1, minWidth: 0 },
  label: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  danger: { color: colors.destructive },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  value: { flexShrink: 0, maxWidth: '50%', color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
});
