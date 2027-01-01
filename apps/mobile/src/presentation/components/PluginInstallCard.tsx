import { useRef, useState } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import type { AnswerQuestion } from '../../domain/chat-transport.ts';
import { font, sans } from '../font.ts';
import type { PluginInstallCardModel } from '../plugin-install-card-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Icon } from './Icon.tsx';

// Desktop components/app/plugin-install-request-card.tsx, without the install: the bot's address and its reason as
// plain text, a line saying where to install, and [Vazgeç]. Dismissing goes to the answer endpoint, never to the
// approval decision.
export function PluginInstallCard({ card, onAnswer }: { card: PluginInstallCardModel; onAnswer?: AnswerQuestion }) {
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const open = card.outcome === null && card.approvalId !== null;
  const dismiss = () => {
    // A second tap while the first is on its way would be a second answer.
    if (inFlight.current || !card.approvalId) return;
    inFlight.current = true;
    setBusy(true);
    Promise.resolve(onAnswer?.(card.approvalId, { dismissed: true })).finally(() => {
      inFlight.current = false;
      setBusy(false);
    });
  };
  const outcomeIcon = card.outcome === 'installed' || card.outcome === 'already_installed'
    ? <Icon name="Check" size={18} color={colors.success} />
    : card.outcome === 'dismissed' ? <Icon name="X" size={18} color={colors.textDim} /> : null;

  return <View accessibilityLabel="Eklenti kurulum isteği" style={styles.card}>
    <View style={styles.head}>
      <Text style={styles.headLabel}>Bot bir eklenti kurmak istiyor</Text>
      {card.outcomeText && <View accessibilityRole="text" accessibilityLiveRegion="polite" style={styles.outcome}>
        {outcomeIcon}<Text style={styles.headLabel}>{card.outcomeText}</Text>
      </View>}
    </View>
    <View style={styles.body}>
      {card.listed && <View>
        <Text selectable style={styles.plugin}>{card.listed.plugin}</Text>
        {card.listed.marketplace !== '' && <Text selectable style={styles.headLabel}>Liste: {card.listed.marketplace}</Text>}
      </View>}
      {card.source !== '' && <Text selectable style={styles.address}>{card.source}</Text>}
      {card.reason !== '' && <View>
        <Text style={styles.headLabel}>Botun gerekçesi</Text>
        <Text selectable style={styles.reason}>{card.reason}</Text>
      </View>}
    </View>
    {open && <View style={styles.actions}>
      <Text style={styles.hint}>{card.desktopHint}</Text>
      {card.error && <Text accessibilityRole="alert" style={styles.error}>{card.error}</Text>}
      <View style={styles.buttons}>
        <Button label="Vazgeç" variant="outline" disabled={busy} onPress={dismiss} />
      </View>
    </View>}
  </View>;
}

const styles = StyleSheet.create({
  card: { backgroundColor: colors.surface, borderRadius: radius['2xl'], padding: spacing.lg, gap: spacing.md },
  head: { flexDirection: 'row', alignItems: 'center', flexWrap: 'wrap', gap: spacing.sm },
  headLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  outcome: { marginLeft: 'auto', flexDirection: 'row', alignItems: 'center', gap: 6 },
  body: { gap: spacing.md },
  plugin: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  address: { color: colors.foreground, fontFamily: font.mono, fontSize: 13, lineHeight: 19, backgroundColor: colors.background, borderRadius: 14, padding: 14, overflow: 'hidden' },
  reason: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  actions: { gap: 10 },
  hint: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  buttons: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: 10 },
});
