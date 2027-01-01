import { FlatList, StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { NoteEntry, VaultSearchHit } from '../../domain/entities.ts';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';

type Row = NoteEntry & { detail?: string };

export const hitRows = (hits: VaultSearchHit[]): Row[] => hits.map((hit) => ({ path: hit.path, name: hit.title, folder: false, detail: hit.snippet || hit.path }));

// Folders and notes of one folder, or what a search found.
export function NotesList({ rows, onOpen }: { rows: Row[]; onOpen: (row: NoteEntry) => void }) {
  return <FlatList data={rows} keyExtractor={(row) => row.path} keyboardShouldPersistTaps="handled" contentContainerStyle={styles.content}
    renderItem={({ item }) => <TouchableOpacity accessibilityRole="button" accessibilityLabel={item.folder ? `${item.name} klasörü` : item.name} style={styles.row} onPress={() => onOpen(item)}>
      <Icon name={item.folder ? icons.project : 'FileText'} size={22} color={colors.mutedForeground} />
      <View style={styles.text}>
        <Text numberOfLines={1} style={styles.name}>{item.name}</Text>
        {item.detail ? <Text numberOfLines={2} style={styles.detail}>{item.detail}</Text> : null}
      </View>
      {item.folder && <>
        {item.notes !== undefined && <Text style={styles.detail}>{item.notes}</Text>}
        <Icon name="ChevronRight" size={18} color={colors.mutedForeground} />
      </>}
    </TouchableOpacity>} />;
}

const styles = StyleSheet.create({
  content: { paddingBottom: spacing['3xl'] },
  row: { minHeight: 52, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  text: { flex: 1, gap: 2 },
  name: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
