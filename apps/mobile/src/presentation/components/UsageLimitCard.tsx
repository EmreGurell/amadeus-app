import { StyleSheet, Text, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Toggle } from './Toggle.tsx';
import type { UsageLimitCardView } from '../usage-limit-card-model.ts';
import { Button } from './Button.tsx';
import { Icon } from './Icon.tsx';

// Above the composer when the chat's last turn ended on a provider usage limit (the desktop's limit card, in the
// phone's own components). Neutral surface; the state line, the switch and the retry come from usageLimitCardView.
export function UsageLimitCard({ card, onToggle, onRetry }: {
  card: UsageLimitCardView;
  onToggle: (enabled: boolean) => void;
  onRetry: () => void;
}) {
  return <View accessibilityRole="summary" accessibilityLabel={card.title} style={styles.card}>
    <View style={styles.head}>
      <Icon name="CircleAlert" size={22} color={colors.mutedForeground} strokeWidth={2} />
      <View style={styles.body}>
        <Text style={styles.title}>{card.title}</Text>
        {card.meta && <Text style={styles.line}>{card.meta}</Text>}
        <Text style={styles.line}>{card.reset}</Text>
        {card.fallback && <Text style={styles.line}>{card.fallback}</Text>}
        {card.note && <Text style={styles.note}>{card.note}</Text>}
        {card.warning && <Text style={styles.line}>{card.warning}</Text>}
      </View>
    </View>
    {card.auto && <View style={styles.row}>
      <Text style={[styles.line, styles.rowLabel]}>Limit yenilenince otomatik devam et</Text>
      <Toggle label="Limit yenilenince otomatik devam et" value={card.auto.enabled} disabled={card.auto.disabled} onChange={onToggle} />
    </View>}
    {card.retry && <View style={styles.actions}>
      <Button label={card.retry.label} variant="outline" onPress={onRetry} />
      {card.manualNote && <Text style={[styles.note, styles.rowLabel]}>{card.manualNote}</Text>}
    </View>}
  </View>;
}

const styles = StyleSheet.create({
  card: { gap: 10, borderRadius: radius['2xl'], backgroundColor: colors.surface, padding: spacing.lg },
  head: { flexDirection: 'row', alignItems: 'flex-start', gap: 10 },
  body: { flex: 1, gap: 2 },
  title: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  line: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  row: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  rowLabel: { flex: 1 },
  actions: { flexDirection: 'row', alignItems: 'center', gap: 10 },
});
