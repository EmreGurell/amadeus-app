import type { ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import type { Edge } from 'react-native-safe-area-context';
import { SafeAreaView } from 'react-native-safe-area-context';
import { colors, spacing } from '../theme.ts';

export function Screen({ children, edges = ['top', 'bottom'], padding = spacing.xl }: { children: ReactNode; edges?: Edge[]; padding?: number }) {
  return <SafeAreaView style={styles.safe} edges={edges}>
    <View style={[styles.screen, padding !== spacing.xl && { padding }]}>{children}</View>
  </SafeAreaView>;
}

const styles = StyleSheet.create({
  safe: { flex: 1, backgroundColor: colors.background },
  screen: { flex: 1, padding: spacing.xl, gap: spacing.lg },
});
