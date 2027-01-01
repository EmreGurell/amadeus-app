import { StyleSheet, View } from 'react-native';
import { spacing } from '../theme.ts';
import { Button } from './Button.tsx';
import { EmptyState } from './EmptyState.tsx';

// What a page shows when its content did not come: a glyph, a word and a retry.
export function LoadFailed({ title, onRetry }: { title: string; onRetry: () => void }) {
  return <View style={styles.center}>
    <View style={styles.text}><EmptyState icon="CloudOff" title={title} /></View>
    <Button label="Tekrar dene" variant="secondary" onPress={onRetry} />
  </View>;
}

const styles = StyleSheet.create({
  center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.xl },
  text: { height: 80 },
});
