import { StyleSheet, Switch, Text, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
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
      <Icon name="CircleAlert" size={15} color={colors.mutedForeground} strokeWidth={2} />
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
      <Switch accessibilityLabel="Limit yenilenince otomatik devam et" value={card.auto.enabled}
        disabled={card.auto.disabled} onValueChange={onToggle} />
    </View>}
    {card.retry && <View style={styles.actions}>
      <Button label={card.retry.label} variant="secondary" onPress={onRetry} />
      {card.manualNote && <Text style={[styles.note, styles.rowLabel]}>{card.manualNote}</Text>}
    </View>}
  </View>;
}

const styles = StyleSheet.create({
  card: {
    gap: spacing.sm, borderRadius: radius.xl, borderWidth: 1, borderColor: colors.border, backgroundColor: colors.surfaceRaised,
    padding: spacing.md,
  },
  head: { flexDirection: 'row', alignItems: 'flex-start', gap: spacing.sm },
  body: { flex: 1, gap: 2 },
  title: { color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.base },
  line: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  note: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  row: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  rowLabel: { flex: 1 },
  actions: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
});
