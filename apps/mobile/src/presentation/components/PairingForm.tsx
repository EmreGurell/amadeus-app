import { useState } from 'react';
import { Platform, StyleSheet, Text, View } from 'react-native';
import type { DeviceEnrollmentInput } from '../../domain/entities.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { font } from '../font.ts';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';

export function PairingForm(props: { busy: boolean; error: string; onSubmit: (input: DeviceEnrollmentInput) => void }) {
  const [draft, setDraft] = useState<DeviceEnrollmentInput>({ platform: Platform.OS === 'android' ? 'android' : 'ios', baseUrl: '', code: '', name: Platform.OS === 'android' ? 'Android' : 'iPhone' });
  const update = (key: keyof DeviceEnrollmentInput, value: string) => setDraft({ ...draft, [key]: value });
  return <View style={styles.panel}>
    <Field style={styles.code} label="Sunucu" value={draft.baseUrl} onChangeText={(v) => update('baseUrl', v)} autoCapitalize="none" />
    <Field style={styles.code} label="Kod" value={draft.code} onChangeText={(v) => update('code', v)} autoCapitalize="characters" maxLength={8} />
    <Field label="Cihaz adı" value={draft.name} onChangeText={(v) => update('name', v)} />
    {props.error && <Text style={styles.error}>{props.error}</Text>}
    <Button label={props.busy ? 'Bağlanıyor' : 'Bağlan'} style={styles.button} disabled={props.busy} onPress={() => props.onSubmit(draft)} />
  </View>;
}

const styles = StyleSheet.create({
  panel: { backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.lg, gap: spacing.md },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  code: { fontFamily: font.mono },
  button: { marginTop: spacing.xs },
});
