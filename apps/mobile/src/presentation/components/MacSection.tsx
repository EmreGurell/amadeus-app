import { useState } from 'react';
import { StyleSheet, Text } from 'react-native';
import { connections } from '../container.ts';
import { useConnectionConfig } from '../hooks/use-connection-config.ts';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Section } from './Section.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';

// The owner's computer: paired from its own screen (Ayarlar > Cihazlar), removed here.
export function MacSection() {
  const { mac } = useConnectionConfig();
  const [removing, setRemoving] = useState(false);
  return <Section title="Bilgisayar">
    {mac ? <SheetGroup>
      <SheetRow icon={icons.computer} label={mac.name} detail="Eklendi" />
      <SheetRow label="Bilgisayarı kaldır" chevron onPress={() => setRemoving(true)} />
    </SheetGroup>
      : <Text style={styles.hint}>Bilgisayarındaki sohbetleri de burada görmek için masaüstünde Ayarlar → Cihazlar → “Bu bilgisayara telefondan ulaş” bölümünü aç ve karekodu telefonun kamerasıyla okut.</Text>}
    <BottomSheet visible={removing} title="Bilgisayarı kaldır" onClose={() => setRemoving(false)}>
      <Text style={styles.hint}>Bilgisayardaki sohbetler bu telefonda görünmez olur, bilgisayarda durur. Yeniden eklemek için yeni karekod gerekir.</Text>
      <Button label="Kaldır" variant="destructive" style={styles.confirm} onPress={() => { void connections.forgetMac().then(() => setRemoving(false)); }} />
    </BottomSheet>
  </Section>;
}

const styles = StyleSheet.create({
  hint: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  confirm: { marginTop: spacing.lg },
});
