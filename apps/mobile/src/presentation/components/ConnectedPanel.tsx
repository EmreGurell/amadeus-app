import { StyleSheet, Text, View } from 'react-native';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { icons } from '../navigation.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { font } from '../font.ts';
import { IconButton } from './IconButton.tsx';
import { Icon } from './Icon.tsx';

export function ConnectedPanel({ config, onForget }: { config: MobileConnectionConfig; onForget: () => void }) {
  return <View style={styles.connected}>
    <Icon name={icons.secure} size={18} color={colors.statusOnline} />
    <Text style={styles.server} numberOfLines={1}>{config.baseUrl}</Text>
    <IconButton icon={icons.forget} label="Eşleşmeyi kaldır" variant="plain" onPress={onForget} />
  </View>;
}

const styles = StyleSheet.create({
  connected: {
    backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg,
    paddingLeft: spacing.lg, paddingRight: spacing.sm, paddingVertical: spacing.sm, gap: spacing.md,
    flexDirection: 'row', alignItems: 'center',
  },
  server: { flex: 1, color: colors.foreground, fontFamily: font.mono, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
