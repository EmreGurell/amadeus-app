import { StyleSheet, Text, View } from 'react-native';
import { colors, spacing, typography } from '../theme.ts';
import { sans } from '../font.ts';

// Plain wordmark for the screens that have no app chrome (pairing, loading).
export function Header() {
  return <View style={styles.header}>
    <Text style={styles.title}>Amadeus</Text>
  </View>;
}

const styles = StyleSheet.create({
  header: { paddingTop: spacing.md, paddingBottom: spacing.lg },
  title: { color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.xl, lineHeight: typography.lineHeight.xl },
});
