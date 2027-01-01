import { useState } from 'react';
import { StyleSheet, Text } from 'react-native';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Section } from './Section.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';

/** The server this phone is paired with. Unpairing asks first: coming back needs a new code. */
export function ConnectedPanel({ config, onForget }: { config: MobileConnectionConfig; onForget: () => void }) {
  const [leaving, setLeaving] = useState(false);
  return <Section title="Bağlantı">
    <SheetGroup>
      <SheetRow icon={icons.secure} label={config.baseUrl.replace(/^https?:\/\//, '')} detail="Bağlı" />
      <SheetRow label="Bu telefonu ayır" chevron onPress={() => setLeaving(true)} />
    </SheetGroup>
    <BottomSheet visible={leaving} title="Telefonu ayır" onClose={() => setLeaving(false)}>
      <Text style={styles.text}>Bu telefon sunucudaki sohbetleri görmez olur, sohbetler sunucuda durur. Yeniden bağlanmak için yeni kod gerekir.</Text>
      <Button label="Ayır" variant="destructive" style={styles.confirm} onPress={() => { setLeaving(false); onForget(); }} />
    </BottomSheet>
  </Section>;
}

const styles = StyleSheet.create({
  text: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  confirm: { marginTop: spacing.lg },
});
