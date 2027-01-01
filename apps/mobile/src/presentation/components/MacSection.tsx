import { useState } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { connections } from '../container.ts';
import { useConnectionConfig } from '../hooks/use-connection-config.ts';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Icon } from './Icon.tsx';
import { IconButton } from './IconButton.tsx';

// The owner's computer: paired from its own screen (Ayarlar > Cihazlar), removed here.
export function MacSection() {
  const { mac } = useConnectionConfig();
  const [removing, setRemoving] = useState(false);
  return <View style={styles.container}>
    <Text style={styles.label}>Bilgisayar</Text>
    {mac ? <View style={styles.row}>
      <Icon name={icons.computer} size={18} color={colors.foreground} />
      <Text style={styles.name} numberOfLines={1}>{mac.name}</Text>
      <IconButton icon={icons.forget} label="Bilgisayarı kaldır" variant="plain" onPress={() => setRemoving(true)} />
    </View>
      : <Text style={styles.hint}>Bilgisayarındaki sohbetleri de burada görmek için masaüstünde Ayarlar → Cihazlar → “Bu bilgisayara telefondan ulaş” bölümünü aç ve karekodu telefonun kamerasıyla okut.</Text>}
    <BottomSheet visible={removing} title="Bilgisayarı kaldır" onClose={() => setRemoving(false)}>
      <Text style={styles.hint}>Bilgisayardaki sohbetler bu telefonda görünmez olur, bilgisayarda durur. Yeniden eklemek için yeni karekod gerekir.</Text>
      <Button label="Kaldır" variant="destructive" style={styles.confirm} onPress={() => { void connections.forgetMac().then(() => setRemoving(false)); }} />
    </BottomSheet>
  </View>;
}

const styles = StyleSheet.create({
  container: { gap: spacing.sm },
  label: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
  row: {
    backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg,
    paddingLeft: spacing.lg, paddingRight: spacing.sm, paddingVertical: spacing.sm, gap: spacing.md, flexDirection: 'row', alignItems: 'center',
  },
  name: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  hint: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 18 },
  confirm: { marginTop: spacing.lg },
});
