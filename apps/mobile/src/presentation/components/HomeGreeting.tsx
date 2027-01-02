import { StyleSheet, Text, View } from 'react-native';
import { font, sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { Mark } from './Mark.tsx';
import { Rise } from './Motion.tsx';

// The empty new chat (Penpot 2.1): the app's mark and one question. `typing`: the keyboard is up, the page is left
// clear (2.2); `note`: the project or computer the chat belongs to.
export function HomeGreeting({ typing = false, note }: { typing?: boolean; note?: string }) {
  return <View style={styles.container}>
    {!typing && <>
      <Mark size={72} bare />
      <Rise><Text style={styles.title}>{'Bugün ne\nyapıyoruz?'}</Text></Rise>
      {note ? <Text numberOfLines={1} style={styles.note}>{note}</Text> : null}
    </>}
  </View>;
}

const styles = StyleSheet.create({
  container: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  title: { color: colors.foreground, ...sans(typography.fontWeight.bold), fontSize: 28, lineHeight: 34, letterSpacing: -0.6, textAlign: 'center' },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingHorizontal: spacing['3xl'] },
});
