import { useState } from 'react';
import { Keyboard, Platform, ScrollView, StyleSheet, Text, View } from 'react-native';
import type { DeviceEnrollmentInput } from '../../domain/entities.ts';
import { font, sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';
import { KeyboardAware } from './KeyboardAware.tsx';
import { Mark } from './Mark.tsx';
import { Screen } from './Screen.tsx';

/** The first page of an unpaired phone (Penpot 1.1, 1.2). */
export function PairingForm(props: { busy: boolean; error: string; onSubmit: (input: DeviceEnrollmentInput) => void }) {
  const [draft, setDraft] = useState<DeviceEnrollmentInput>({ platform: Platform.OS === 'android' ? 'android' : 'ios', baseUrl: '', code: '', name: Platform.OS === 'android' ? 'Android' : 'iPhone' });
  const update = (key: keyof DeviceEnrollmentInput, value: string) => setDraft({ ...draft, [key]: value });
  const badAddress = props.error.startsWith('Sunucu adresi');
  return <Screen><KeyboardAware>
    <ScrollView keyboardShouldPersistTaps="handled" keyboardDismissMode="interactive" contentContainerStyle={styles.content}>
      <Mark size={56} />
      <View style={styles.titles}>
        <Text accessibilityRole="header" style={styles.title}>Sunucuna bağlan</Text>
        <Text style={styles.text}>Kodu masaüstünde Ayarlar, Cihazlar bölümünde bulursun.</Text>
      </View>
      <Field label="Sunucu" value={draft.baseUrl} onChangeText={(v) => update('baseUrl', v)} placeholder="https://" autoCapitalize="none" autoCorrect={false} keyboardType="url" error={badAddress ? props.error : undefined} />
      <Field label="Kod" value={draft.code} onChangeText={(v) => update('code', v)} autoCapitalize="characters" autoCorrect={false} maxLength={8} error={badAddress ? undefined : props.error || undefined} />
      <Field label="Cihaz adı" value={draft.name} onChangeText={(v) => update('name', v)} />
    </ScrollView>
    <Button label={props.busy ? 'Bağlanıyor' : props.error ? 'Tekrar dene' : 'Bağlan'} style={styles.button} disabled={props.busy} onPress={() => { Keyboard.dismiss(); props.onSubmit(draft); }} />
  </KeyboardAware></Screen>;
}

const styles = StyleSheet.create({
  content: { paddingTop: 44, paddingBottom: spacing.xl, gap: 18 },
  titles: { gap: spacing.sm, marginBottom: 10 },
  title: { color: colors.foreground, ...sans('700'), fontSize: typography.fontSize.xl, lineHeight: typography.lineHeight.xl, letterSpacing: -0.6 },
  text: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  button: { marginHorizontal: -10 },
});
