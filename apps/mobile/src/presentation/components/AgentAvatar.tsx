import { useState, type ReactNode } from 'react';
import { Image, StyleSheet, Text, View } from 'react-native';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { sans } from '../font.ts';
import { useImageUri } from '../hooks/use-image-uri.ts';
import { initialOf } from '../subagent-model.ts';
import { colors, radius, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';
import { ProviderLogo } from './ProviderLogo.tsx';

// Desktop agent-avatar.tsx: a rounded square (rounded-md). `circle` is for slots the desktop clips round (the sidebar's
// SidebarChatLeading), so a chat row keeps the same silhouette whether it shows an avatar or a provider logo.
// `fallback` replaces the initial when there is no picture or it fails to load: chat rows pass their provider logo.
export function AgentAvatar({ avatar, size = 28, shape = 'square', fallback }: {
  avatar: AgentAvatarModel; size?: number; shape?: 'square' | 'circle'; fallback?: ReactNode;
}) {
  // The uri that failed, not a boolean: a new rev is a new uri and gets its own attempt without a reset effect.
  const [failedUri, setFailedUri] = useState<string | null>(null);
  const shown = useImageUri(avatar.kind === 'image' ? avatar.uri : null, avatar.kind === 'image' ? avatar.headers : {});
  const box = { width: size, height: size, borderRadius: shape === 'circle' ? size / 2 : radius.md };
  if (avatar.kind === 'logo') return <ProviderLogo brand={avatar.brand} size={size} />;
  if (avatar.kind === 'search') {
    return <View accessible accessibilityRole="image" accessibilityLabel={avatar.name} style={[styles.initial, box]}>
      <Icon name="Search" size={Math.round(size * 0.58)} color={colors.mutedForeground} strokeWidth={1.75} />
    </View>;
  }
  if (avatar.kind === 'image' && shown !== null && failedUri !== avatar.uri) {
    // force-cache: the rev in the URL makes it content-addressed (a changed avatar is a new URL), so a cached copy is
    // never stale and the phone skips revalidating it on every list render. The backend marks rev'd responses immutable.
    return <Image accessible accessibilityRole="image" accessibilityLabel={avatar.name}
      source={shown === avatar.uri ? { uri: shown, headers: avatar.headers, cache: 'force-cache' } : { uri: shown }}
      style={[styles.image, box]} resizeMode="cover" onError={() => setFailedUri(avatar.uri)} />;
  }
  // No avatar, or it failed to load (404, network): the caller's fallback, else the agent's initial on the avatar colour.
  if (fallback !== undefined) return fallback;
  return <View accessible accessibilityRole="image" accessibilityLabel={avatar.name} style={[styles.initial, box]}>
    <Text style={[styles.letter, { fontSize: Math.round(size * 0.46) }]}>{initialOf(avatar.name)}</Text>
  </View>;
}

const styles = StyleSheet.create({
  image: { backgroundColor: colors.avatar },
  initial: { backgroundColor: colors.avatar, alignItems: 'center', justifyContent: 'center' },
  letter: { color: colors.foreground, ...sans(typography.fontWeight.semibold) },
});
