import { useState } from 'react';
import { Pressable, StyleSheet, Text, View } from 'react-native';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { CHARACTER_PRESETS } from '../character/bot-character-presets.ts';
import { font, sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { Character } from './Character.tsx';
import { Rise } from './Motion.tsx';

// The empty new chat (Penpot 2.1). A bot with a picture of its own shows that picture: the server sends no more than
// the PNG. Otherwise one of the desktop's characters stands here, moving; a tap brings the next one.
// `small`: the keyboard is up and only the character stays; `note`: the project or computer the chat belongs to.
export function HomeGreeting({ avatar, moving, small = false, note }: { avatar: AgentAvatarModel | null; moving: boolean; small?: boolean; note?: string }) {
  const [turn, setTurn] = useState(0);
  const character = CHARACTER_PRESETS[turn % CHARACTER_PRESETS.length]!;
  return <View style={styles.container}>
    {avatar?.kind === 'image' ? <AgentAvatar avatar={avatar} size={112} />
      : <Pressable accessibilityRole="button" accessibilityLabel={`${character.name}, değiştirmek için dokun`} onPress={() => setTurn(turn + 1)}>
        <Character character={character} size={128} moving={moving} />
      </Pressable>}
    {!small && <Rise><Text style={styles.title}>{'Bugün ne\nyapıyoruz?'}</Text></Rise>}
    {!small && note ? <Text numberOfLines={1} style={styles.note}>{note}</Text> : null}
  </View>;
}

const styles = StyleSheet.create({
  container: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  title: { color: colors.foreground, ...sans(typography.fontWeight.bold), fontSize: 28, lineHeight: 34, letterSpacing: -0.6, textAlign: 'center' },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingHorizontal: spacing['3xl'] },
});
