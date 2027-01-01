import { StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';

const ICON_SIZE = 32;

// A quiet placeholder: one glyph and one short word, no explanation.
export function EmptyState({ icon, title }: { icon: IconName; title: string }) {
  return <View style={styles.container}>
    <Icon name={icon} size={ICON_SIZE} color={colors.mutedForeground} />
    <Text style={styles.title}>{title}</Text>
  </View>;
}

const styles = StyleSheet.create({
  container: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  title: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base, textAlign: 'center' },
});
