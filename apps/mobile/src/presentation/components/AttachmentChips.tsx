import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { AttachmentDraft } from '../../application/attachment-drafts.ts';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';

// The files on the next message: each shows its state and can be taken off. A failed one carries its reason below.
export function AttachmentChips({ items, onRemove }: { items: AttachmentDraft[]; onRemove: (key: string) => void }) {
  if (items.length === 0) return null;
  const failed = items.find((item) => item.status === 'error');
  return <View style={styles.wrap}>
    <View style={styles.row}>
      {items.map((item) => <View key={item.key} style={[styles.chip, item.status === 'error' && styles.chipError]}>
        <Icon name={item.status === 'error' ? 'CircleAlert' : item.status === 'uploading' ? 'LoaderCircle' : 'Paperclip'} size={16}
          color={item.status === 'error' ? colors.errorSoft : colors.mutedForeground} />
        <Text numberOfLines={1} style={styles.name}>{item.name}</Text>
        <TouchableOpacity accessibilityRole="button" accessibilityLabel={`${item.name} ekini kaldır`} hitSlop={8} onPress={() => onRemove(item.key)}>
          <Icon name="X" size={16} color={colors.mutedForeground} />
        </TouchableOpacity>
      </View>)}
    </View>
    {failed?.error && <Text style={styles.error}>{failed.name}: {failed.error}</Text>}
  </View>;
}

const styles = StyleSheet.create({
  wrap: { gap: spacing.xs },
  row: { flexDirection: 'row', flexWrap: 'wrap', gap: spacing.sm },
  chip: { maxWidth: '100%', flexDirection: 'row', alignItems: 'center', minHeight: 36, gap: 6, backgroundColor: colors.surface, borderRadius: 18, paddingHorizontal: 14 },
  chipError: { borderWidth: 1, borderColor: colors.errorSoft },
  name: { flexShrink: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
