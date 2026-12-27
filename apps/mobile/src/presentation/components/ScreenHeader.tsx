import type { ReactNode } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { useDrawer } from '../drawer-context.ts';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { IconButton } from './IconButton.tsx';
import { Icon } from './Icon.tsx';

const SLOT_SIZE = 40;

// Drawer button left, plain title centred, optional action right. The side
// slots have equal width so the title stays centred without a right action.
export function ScreenHeader({ title, subtitle, onSubtitlePress, right }: {
  title: string; subtitle?: string; onSubtitlePress?: () => void; right?: ReactNode;
}) {
  const { open } = useDrawer();
  return <View style={styles.row}>
    <View style={styles.slot}><IconButton icon={icons.drawer} label="Kenar çubuğunu aç" onPress={open} /></View>
    <View style={styles.center}>
      <Text numberOfLines={1} style={styles.title}>{title}</Text>
      {subtitle ? onSubtitlePress
        ? <TouchableOpacity accessibilityRole="button" accessibilityLabel={`Ajan: ${subtitle}`} hitSlop={8} style={styles.subtitleRow} onPress={onSubtitlePress}>
          <Text numberOfLines={1} style={styles.subtitle}>{subtitle}</Text>
          <Icon name="ChevronDown" size={12} color={colors.mutedForeground} strokeWidth={2} />
        </TouchableOpacity>
        : <Text numberOfLines={1} style={styles.subtitle}>{subtitle}</Text> : null}
    </View>
    <View style={[styles.slot, styles.right]}>{right}</View>
  </View>;
}

const styles = StyleSheet.create({
  row: { flexDirection: 'row', alignItems: 'center', gap: spacing.md },
  // 40pt slot; icon buttons are 32pt boxes since the desktop metrics, so centre them vertically.
  slot: { width: SLOT_SIZE, height: SLOT_SIZE, justifyContent: 'center' },
  right: { alignItems: 'flex-end', justifyContent: 'center' },
  center: { flex: 1, alignItems: 'center' },
  subtitleRow: { flexDirection: 'row', alignItems: 'center', gap: 2 },
  subtitle: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  title: {
    textAlign: 'center', color: colors.foreground, ...sans(typography.fontWeight.semibold),
    fontSize: typography.fontSize.md,
  },
});
