import { Pressable, StyleSheet, Text, View } from 'react-native';
import { gatewayCompatMessage, type GatewayCompat } from '@amadeus/chat-core';
import { font, sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Header } from './Header.tsx';
import { Screen } from './Screen.tsx';

// Full-screen stop for an incompatible gateway. The message is the shared Turkish copy.
export function GatewayCompatBlock({ compat, busy, onRetry }: { compat: GatewayCompat; busy: boolean; onRetry: () => void }) {
  return <Screen>
    <Header />
    <View style={styles.body} accessibilityRole="alert">
      <Text style={styles.title}>Gateway ile uyumsuz</Text>
      <Text style={styles.text}>{gatewayCompatMessage(compat)}</Text>
      <Button label="Yeniden dene" variant="outline" disabled={busy} onPress={onRetry} style={styles.button} />
    </View>
  </Screen>;
}

// A single dismissible line for a warning (unknown version, optional feature missing).
export function GatewayCompatBanner({ compat, onDismiss }: { compat: GatewayCompat; onDismiss: () => void }) {
  return <View style={styles.banner} accessibilityRole="alert">
    <Text style={styles.bannerText}>{gatewayCompatMessage(compat)}</Text>
    <Pressable accessibilityRole="button" accessibilityLabel="Uyarıyı kapat" onPress={onDismiss}><Text style={styles.bannerText}>Kapat</Text></Pressable>
  </View>;
}

const styles = StyleSheet.create({
  body: { gap: spacing.md },
  title: { color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.lg },
  text: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  button: { alignSelf: 'flex-start' },
  banner: { flexDirection: 'row', alignItems: 'center', gap: spacing.md, backgroundColor: colors.card, borderBottomWidth: 1, borderColor: colors.border, paddingHorizontal: spacing.lg, paddingVertical: spacing.sm },
  bannerText: { flexShrink: 1, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
