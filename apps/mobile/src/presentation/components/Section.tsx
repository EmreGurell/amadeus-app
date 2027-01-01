import type { ReactNode } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';
import { Press } from './Motion.tsx';

/** A small grey heading over what belongs to it. */
export function Section({ title, action, children }: { title: string; action?: { icon: IconName; label: string; onPress: () => void; disabled?: boolean }; children: ReactNode }) {
  return <View style={styles.section}>
    <View style={styles.head}>
      <Text accessibilityRole="header" style={styles.title}>{title}</Text>
      {action && <Press label={action.label} onPress={action.onPress} disabled={action.disabled} style={styles.action}><Icon name={action.icon} size={20} color={colors.mutedForeground} /></Press>}
    </View>
    {children}
  </View>;
}

const styles = StyleSheet.create({
  section: { marginTop: spacing.lg },
  head: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', minHeight: 30, marginBottom: 2 },
  title: { flex: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  action: { width: 36, height: 30, alignItems: 'center', justifyContent: 'center', marginRight: -8 },
});
