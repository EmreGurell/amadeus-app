import { useState } from 'react';
import { Pressable, StyleSheet, Text, View } from 'react-native';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { CHARACTER_PRESETS } from '../character/bot-character-presets.ts';
import { sans } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { Character } from './Character.tsx';

// The empty new chat (Penpot 2.1). A bot with a picture of its own shows that picture: the server sends no more than
// the PNG. Otherwise one of the desktop's characters stands here, moving; a tap brings the next one.
export function HomeGreeting({ avatar, moving }: { avatar: AgentAvatarModel | null; moving: boolean }) {
  const [turn, setTurn] = useState(0);
  const character = CHARACTER_PRESETS[turn % CHARACTER_PRESETS.length]!;
  return <View style={styles.container}>
    {avatar?.kind === 'image' ? <AgentAvatar avatar={avatar} size={112} />
      : <Pressable accessibilityRole="button" accessibilityLabel={`${character.name}, değiştirmek için dokun`} onPress={() => setTurn(turn + 1)}>
        <Character character={character} size={128} moving={moving} />
      </Pressable>}
    <Text style={styles.title}>{'Bugün ne\nyapıyoruz?'}</Text>
  </View>;
}

const styles = StyleSheet.create({
  container: { flex: 1, alignItems: 'center', justifyContent: 'center', gap: spacing.md },
  title: { color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: 28, lineHeight: 34, letterSpacing: -0.6, textAlign: 'center' },
});
