import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, typography } from '../theme.ts';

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
  strip: { minHeight: 44, flexDirection: 'row', alignItems: 'center', gap: 10, borderRadius: 22, backgroundColor: colors.surface, paddingHorizontal: 16 },
  dot: { width: 9, height: 9, borderRadius: 4.5, backgroundColor: colors.foreground },
  label: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  view: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.sm },
});
