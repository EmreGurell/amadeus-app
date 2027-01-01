import { useSyncExternalStore } from 'react';
import { Platform, StyleSheet, Text, View } from 'react-native';
import { THEME_CHOICES, themeChoiceLabel } from '../../application/theme-choice.ts';
import { themeChoice } from '../container.ts';
import { sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Segments } from './Segments.tsx';

const OPTIONS = THEME_CHOICES.map((id) => ({ id, label: themeChoiceLabel[id] }));

// Android has no colours that follow the theme yet (dynamic-color.ts): it stays black and offers no choice.
export function ThemeSection() {
  const current = useSyncExternalStore(themeChoice.subscribe, themeChoice.get);
  if (Platform.OS !== 'ios') return null;
  return <View style={styles.container}>
    <Text style={styles.label}>Tema</Text>
    <Segments label="Tema" value={current} options={OPTIONS} onChange={themeChoice.set} />
  </View>;
}

const styles = StyleSheet.create({
  container: { gap: spacing.sm },
  label: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
});
