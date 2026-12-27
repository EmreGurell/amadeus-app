import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';

// A reminder above the composer while permission cards wait for an answer, so a
// card scrolled out of sight (or a turn stuck on it) is never a mystery.
export function PendingApprovalStrip({ count, onView }: { count: number; onView: () => void }) {
  if (count === 0) return null;
  return <View accessibilityRole="alert" accessibilityLabel="Bekleyen izinler" style={styles.strip}>
    <View style={styles.dot} />
    <Text numberOfLines={1} style={styles.label}>{count > 1 ? `${count} izin bekliyor` : 'İzin bekliyor'}</Text>
    <TouchableOpacity accessibilityRole="button" hitSlop={8} onPress={onView}>
      <Text style={styles.view}>Görüntüle</Text>
    </TouchableOpacity>
  </View>;
}

const styles = StyleSheet.create({
  strip: {
    flexDirection: 'row', alignItems: 'center', gap: spacing.sm, borderRadius: radius.lg, borderWidth: 1,
    borderColor: colors.warning, paddingHorizontal: spacing.md, paddingVertical: spacing.sm,
  },
  dot: { width: 6, height: 6, borderRadius: 3, backgroundColor: colors.warning },
  label: { flex: 1, color: colors.warning, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  view: { color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
});
