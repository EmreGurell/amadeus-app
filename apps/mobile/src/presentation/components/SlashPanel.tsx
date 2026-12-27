import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { SheetRow } from './SheetRow.tsx';

// An option without onPress is a read-only line.
export interface SlashOption { id: string; label: string; detail?: string; onPress?: () => void }
export interface SlashGroup { title: string; options: SlashOption[] }

// The "/" menu. A modal sheet would take focus from the composer while the
// person is still typing the filter, so this sits right above it instead.
export function SlashPanel({ groups }: { groups: SlashGroup[] }) {
  if (groups.length === 0) return null;
  return <View style={styles.panel}>
    <ScrollView keyboardShouldPersistTaps="handled" bounces={false}>
      {groups.map((group) => <View key={group.title}>
        <Text style={styles.heading}>{group.title}</Text>
        {group.options.map((option) => <SheetRow key={option.id} label={option.label} detail={option.detail} onPress={option.onPress} />)}
      </View>)}
    </ScrollView>
  </View>;
}

const styles = StyleSheet.create({
  panel: {
    maxHeight: 260, backgroundColor: colors.card, borderRadius: radius['2xl'], borderWidth: 1, borderColor: colors.border,
    paddingHorizontal: spacing.lg, paddingVertical: spacing.sm,
  },
  heading: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingTop: spacing.sm },
});
