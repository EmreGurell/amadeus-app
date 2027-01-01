import { StyleSheet, Text, View } from 'react-native';
import { contextUsageLabel, formatContextTokens, type ContextUsage } from '../context-usage.ts';
import { font } from '../font.ts';
import { colors, faded } from '../theme.ts';

const fill = { ok: faded('mutedForeground', 0.6), warn: colors.warning, high: colors.error };
const ink = { ok: colors.textDim, warn: colors.warning, high: colors.error };

// Desktop context-gauge.tsx:3,11-18: 40×5 meter, 6px gap, 12px label, Classic tokens.
export function ContextGauge({ usage }: { usage: ContextUsage }) {
  return <View accessible accessibilityRole="progressbar" accessibilityLabel={`Bağlam ${usage.percent}% dolu`}
    accessibilityValue={{ min: 0, max: 100, now: usage.percent, text: `${usage.percent}%` }}
    accessibilityHint={`${formatContextTokens(usage.tokens)} / ${formatContextTokens(usage.window)} token`} style={styles.row}>
    <View style={styles.track}>
      <View style={[styles.fill, { width: `${usage.percent}%`, backgroundColor: fill[usage.level] }]} />
    </View>
    <Text style={[styles.label, { color: ink[usage.level] }]}>{contextUsageLabel(usage)}</Text>
  </View>;
}

const styles = StyleSheet.create({
  row: { minHeight: 40, flexDirection: 'row', alignItems: 'center', justifyContent: 'flex-end', gap: 6 },
  track: { width: 40, height: 5, flexShrink: 0, overflow: 'hidden', borderRadius: 9999, backgroundColor: colors.muted },
  fill: { height: '100%', borderRadius: 9999 },
  label: { flexShrink: 1, fontFamily: font.sans, fontSize: 12 },
});
