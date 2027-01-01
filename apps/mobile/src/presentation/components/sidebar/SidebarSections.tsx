import { useSyncExternalStore } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import { chatActivity, countChatActivity, describeSessionActivity } from '../../../application/chat-activity.ts';
import type { ChatSearchHit, ChatSessionSummary } from '../../../domain/entities.ts';
import { placeOfChat } from '../../../domain/places.ts';
import { font, sans } from '../../font.ts';
import type { ChatSearchState } from '../../hooks/use-chat-search.ts';
import type { VaultSearchState } from '../../hooks/use-vault-search.ts';
import { icons } from '../../navigation.ts';
import { snippetParts, type SidebarGroups } from '../../sidebar-model.ts';
import { colors, spacing, typography } from '../../theme.ts';
import { Icon } from '../Icon.tsx';
import { Section } from '../Section.tsx';
import { ChatStatusIndicator, ProjectActivityBadge } from './ChatActivity.tsx';

// Marks a chat that lives on the computer.
function PlaceMark({ chatId }: { chatId: number }) {
  return placeOfChat(chatId) === 'mac' ? <Icon name={icons.computer} size={18} color={colors.mutedForeground} /> : null;
}
const placeLabel = (chatId: number) => (placeOfChat(chatId) === 'mac' ? 'Bilgisayarda' : null);

// The title travels with the route so the chat does not wait for a second fetch.
export function chatHref(session: { id: number; title: string }): string {
  return `/sohbet/${session.id}?title=${encodeURIComponent(session.title)}`;
}
export const projectHref = (project: { id: number; name: string }): string => `/proje/${project.id}?name=${encodeURIComponent(project.name)}`;

// A chat of the side menu: its title, and on the right what goes on in it.
export function SessionRow({ session, active, onOpen }: { session: ChatSessionSummary; active: boolean; onOpen: (href: string) => void }) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const status = activity.get(session.id) ?? 'idle';
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[session.title, placeLabel(session.id), status === 'running' ? 'Çalışıyor' : status === 'awaiting' ? 'Onay bekliyor' : null].filter(Boolean).join(', ')} accessibilityState={{ selected: active }}
    style={[styles.row, active && styles.active]} onPress={() => onOpen(chatHref(session))}>
    <Text numberOfLines={1} style={styles.title}>{session.title}</Text>
    <PlaceMark chatId={session.id} />
    <ChatStatusIndicator status={status} size={18} decorative />
  </TouchableOpacity>;
}

export function ProjectRow({ group, active, onOpen }: { group: SidebarGroups['projects'][number]; active: boolean; onOpen: (href: string) => void }) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const counts = countChatActivity(group.sessions.map((session) => session.id), activity);
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[group.project.name, describeSessionActivity(counts)].filter(Boolean).join(', ')} accessibilityState={{ selected: active }}
    style={[styles.row, active && styles.active]} onPress={() => onOpen(projectHref(group.project))}>
    <Text numberOfLines={1} style={styles.title}>{group.project.name}</Text>
    <ProjectActivityBadge counts={counts} />
  </TouchableOpacity>;
}

// Chats whose title or messages match; a message match shows its snippet with the match emphasized.
export function SearchResultsSection({ search, onOpen }: { search: ChatSearchState; onOpen: (href: string) => void }) {
  return <Section title="Sohbetler">
    {search.status === 'error' ? <Text style={styles.empty}>Arama yapılamadı</Text>
      : search.hits.length === 0 ? <Text style={styles.empty}>{search.status === 'ready' ? 'Sonuç yok' : 'Aranıyor'}</Text>
        : search.hits.map((hit) => <HitRow key={hit.id} hit={hit} onOpen={onOpen} />)}
  </Section>;
}

function HitRow({ hit, onOpen }: { hit: ChatSearchHit; onOpen: (href: string) => void }) {
  const parts = hit.match.kind === 'message' ? snippetParts(hit.match.snippet, hit.match.matchStart, hit.match.matchLength) : null;
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[hit.title, placeLabel(hit.id)].filter(Boolean).join(', ')} style={styles.hit} onPress={() => onOpen(chatHref(hit))}>
    <View style={styles.hitText}>
      <Text numberOfLines={1} style={styles.title}>{hit.title}</Text>
      {parts && <Text numberOfLines={2} style={styles.snippet}>{parts.before}<Text style={styles.match}>{parts.match}</Text>{parts.after}</Text>}
    </View>
    <PlaceMark chatId={hit.id} />
  </TouchableOpacity>;
}

// Notes, shown only when the server searched them and found something. A row opens the note.
export function VaultResultsSection({ vault, onOpen }: { vault: VaultSearchState; onOpen: (href: string) => void }) {
  if (vault.status !== 'ready' || vault.result.hits.length === 0) return null;
  return <Section title={vault.result.mode === 'keyword' ? 'Notlar, yalnız kelime araması' : 'Notlar'}>
    {vault.result.hits.map((hit) => <TouchableOpacity key={hit.path} accessibilityRole="button" accessibilityLabel={hit.title} style={styles.hit} onPress={() => onOpen(`/not?yol=${encodeURIComponent(hit.path)}`)}>
      <Icon name="FileText" size={22} color={colors.mutedForeground} />
      <View style={styles.hitText}>
        <Text numberOfLines={1} style={styles.title}>{hit.title}</Text>
        <Text numberOfLines={2} style={styles.snippet}>{hit.snippet || hit.path}</Text>
      </View>
    </TouchableOpacity>)}
  </Section>;
}

const styles = StyleSheet.create({
  // The chosen row's pane reaches a little past the text, so the words of all rows stay in one line.
  row: { minHeight: 47, flexDirection: 'row', alignItems: 'center', gap: 10, marginHorizontal: -12, paddingHorizontal: 12, borderRadius: 16 },
  active: { backgroundColor: colors.sidebarActive },
  title: { flex: 1, color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  hit: { minHeight: 56, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: spacing.sm },
  hitText: { flex: 1, minWidth: 0 },
  snippet: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  match: { color: colors.foreground, ...sans('600') },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, paddingVertical: spacing.sm },
});
