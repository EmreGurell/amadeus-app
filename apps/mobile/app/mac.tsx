import { useLocalSearchParams, useRouter } from 'expo-router';
import { useMemo, useState } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { parseMacInvite, sameServer } from '../src/link/mac-link.ts';
import { Button } from '../src/presentation/components/Button.tsx';
import { Header } from '../src/presentation/components/Header.tsx';
import { Icon } from '../src/presentation/components/Icon.tsx';
import { Screen } from '../src/presentation/components/Screen.tsx';
import { connections } from '../src/presentation/container.ts';
import { font, sans } from '../src/presentation/font.ts';
import { useConnectionConfig } from '../src/presentation/hooks/use-connection-config.ts';
import { pairWithMac } from '../src/presentation/mac-tunnel.ts';
import { icons } from '../src/presentation/navigation.ts';
import { colors, spacing, typography } from '../src/presentation/theme.ts';

// amadeus://mac?...: the link in the QR code on the computer's screen. Any page or message can open such a link, so
// nothing happens before the person says yes.
export default function PairMac() {
  const router = useRouter();
  const params = useLocalSearchParams();
  const invite = useMemo(() => parseMacInvite(params), [JSON.stringify(params)]);
  const { server, mac } = useConnectionConfig();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  if (server === undefined) return <Screen><Header /></Screen>;
  const home = () => router.replace(server ? '/' : '/pairing');
  const problem = !invite ? 'Bu bağlantı geçerli değil. Bilgisayarında yeni bir karekod oluştur.'
    : !server ? 'Önce telefonu sunucuna bağla, sonra karekodu yeniden okut.'
      : !sameServer(server.baseUrl, invite.serverUrl) ? 'Bilgisayarın başka bir sunucuya bağlı. İkisi aynı sunucuda olmalı.' : null;
  const pair = async () => {
    setBusy(true); setError('');
    try {
      await pairWithMac(connections, invite!);
      connections.setActive('mac');
      home();
    } catch (failure) {
      setError(failure instanceof Error && failure.message ? failure.message : 'Eşleştirilemedi.');
      setBusy(false);
    }
  };
  return <Screen>
    <View style={styles.center}>
      <Icon name={icons.computer} size={36} color={colors.foreground} />
      <Text style={styles.title}>{problem ? 'Bilgisayar eklenemedi' : `${invite!.name} eklensin mi?`}</Text>
      <Text style={styles.body}>{problem ?? `Bu telefon o bilgisayardaki sohbetleri görür ve sürdürür.${mac ? ` Şimdiki bilgisayarın (${mac.name}) yerine geçer.` : ''} Karekodu sen oluşturmadıysan vazgeç.`}</Text>
      {error !== '' && <Text accessibilityRole="alert" style={styles.error}>{error}</Text>}
    </View>
    <View style={styles.actions}>
      {!problem && <Button label={busy ? 'Bağlanıyor' : 'Bilgisayarı ekle'} disabled={busy} onPress={() => void pair()} />}
      <Button label={problem ? 'Tamam' : 'Vazgeç'} variant="ghost" disabled={busy} onPress={home} />
    </View>
  </Screen>;
}

const styles = StyleSheet.create({
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md, paddingHorizontal: spacing.lg },
  title: { color: colors.foreground, textAlign: 'center', ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.xl, lineHeight: typography.lineHeight.xl },
  body: { color: colors.mutedForeground, textAlign: 'center', fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 21 },
  error: { color: colors.errorSoft, textAlign: 'center', fontFamily: font.sans, fontSize: typography.fontSize.sm },
  actions: { gap: spacing.sm, paddingBottom: spacing.lg },
});
