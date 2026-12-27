import { StyleSheet, View } from 'react-native';
import { EmptyState } from './EmptyState.tsx';
import { IconButton } from './IconButton.tsx';
import { icons } from '../navigation.ts';
import { spacing } from '../theme.ts';

// The failed-load placeholder the read-only screens share: a glyph, a word and a retry button.
export function LoadFailed({ title, onRetry }: { title: string; onRetry: () => void }) {
  return <View style={styles.center}>
    <EmptyState icon="CloudOff" title={title} />
    <IconButton icon={icons.refresh} label="Tekrar dene" onPress={onRetry} />
  </View>;
}

const styles = StyleSheet.create({ center: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md } });
