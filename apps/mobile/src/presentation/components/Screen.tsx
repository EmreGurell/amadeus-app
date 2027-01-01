import type { ReactNode } from 'react';
import { StyleSheet, View } from 'react-native';
import { SafeAreaView } from 'react-native-safe-area-context';
import { colors, spacing } from '../theme.ts';
import { TabBar } from './TabBar.tsx';

export const SIDE = 22;

/** A page under its header. `tabs`: one of the four places of the bottom menu. */
export function Screen({ children, tabs = false }: { children: ReactNode; tabs?: boolean }) {
  return <SafeAreaView style={styles.safe} edges={['top', 'bottom']}>
    <View style={styles.screen}>{children}</View>
    {tabs && <TabBar />}
  </SafeAreaView>;
}

const styles = StyleSheet.create({
  safe: { flex: 1, backgroundColor: colors.background },
  screen: { flex: 1, paddingHorizontal: SIDE, gap: spacing.lg },
});
