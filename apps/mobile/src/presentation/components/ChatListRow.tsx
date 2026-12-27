import { useSyncExternalStore } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { chatActivity } from '../../application/chat-activity.ts';
import { chatBrandLabel } from '../../application/provider-brand.ts';
import type { Agent, ChatSessionSummary } from '../../domain/entities.ts';
import { chatRowAvatar, type AgentAvatarModel } from '../agent-avatar-model.ts';
import { activityOf, formatRelativeTime } from '../chat-list-row-model.ts';
import { font, sans } from '../font.ts';
import { colors, radius } from '../theme.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { ProviderLogo } from './ProviderLogo.tsx';
import { ChatStatusIndicator } from './sidebar/ChatActivity.tsx';

// Desktop chat-list-row.tsx: shared large row; sidebar rows stay compact.
export function ChatListRow({ session, now, active = false, preview, agents, avatarOf, onOpen }: {
  session: ChatSessionSummary;
  now: Date;
  active?: boolean;
  preview?: string | null;
  agents?: readonly Agent[];
  // Desktop SidebarChatLeading at 36px: the agent's avatar when it has one, the provider plate otherwise.
  avatarOf?: (agentId: string) => AgentAvatarModel;
  onOpen: (sessionId: number) => void;
}) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const status = activity.get(session.id) ?? 'idle';
  const avatar = chatRowAvatar(session.agentId, avatarOf);
  const logo = <ProviderLogo brand={session.brand} size={36} />;
  const source = agents?.find((agent) => agent.id === session.agentId)?.name ?? chatBrandLabel(session.brand);
  const meta = [source, formatRelativeTime(activityOf(session), now)].filter(Boolean).join(' · ');
  return <TouchableOpacity accessibilityRole="button" accessibilityState={{ selected: active }}
    accessibilityLabel={[session.title, status === 'running' ? 'Çalışıyor' : status === 'awaiting' ? 'Onay bekliyor' : null].filter(Boolean).join(', ')}
    style={[styles.row, active && styles.active]} onPress={() => onOpen(session.id)}>
    <View style={styles.leading}>
      <View testID="chat-status-slot" style={styles.statusSlot}><ChatStatusIndicator status={status} decorative /></View>
      {avatar ? <AgentAvatar avatar={avatar} size={36} shape="circle" fallback={logo} /> : logo}
    </View>
    <View style={styles.text}>
      <Text numberOfLines={1} style={styles.title}>{session.title}</Text>
      <Text numberOfLines={1} style={styles.meta}>{meta}</Text>
      {preview ? <Text numberOfLines={1} style={styles.preview}>{preview}</Text> : null}
    </View>
  </TouchableOpacity>;
}

const styles = StyleSheet.create({
  row: { minHeight: 56, flexDirection: 'row', alignItems: 'center', gap: 14, borderRadius: radius.xl, paddingHorizontal: 12, paddingVertical: 8 },
  active: { backgroundColor: colors.surface },
  leading: { flexDirection: 'row', alignItems: 'center', gap: 4, flexShrink: 0 },
  statusSlot: { width: 12, height: 12, flexShrink: 0, alignItems: 'center', justifyContent: 'center' },
  text: { flex: 1, minWidth: 0, gap: 2 },
  title: { color: colors.foreground, ...sans('500'), fontSize: 15, lineHeight: 20 },
  meta: { color: colors.textDim, fontFamily: font.sans, fontSize: 12, lineHeight: 16 },
  preview: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: 12, lineHeight: 16 },
});
