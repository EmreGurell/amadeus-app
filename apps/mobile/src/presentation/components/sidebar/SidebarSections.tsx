import { chatActivity, countChatActivity, describeSessionActivity } from '../../../application/chat-activity.ts';
import { ChatStatusIndicator, ProjectActivityBadge } from './ChatActivity.tsx';
import { useState, useSyncExternalStore } from 'react';
import { StyleSheet, Text, TouchableOpacity, View } from 'react-native';
import type { ChatSearchHit, ChatSessionSummary } from '../../../domain/entities.ts';
import { placeOfChat } from '../../../domain/places.ts';
import { font, sans } from '../../font.ts';
import type { SidebarStatus } from '../../hooks/use-sidebar-data.ts';
import { icons } from '../../navigation.ts';
import type { ChatSearchState } from '../../hooks/use-chat-search.ts';
import type { VaultSearchState } from '../../hooks/use-vault-search.ts';
import { snippetParts, type SidebarGroups } from '../../sidebar-model.ts';
import { colors, radius, spacing, typography } from '../../theme.ts';
import { chatRowAvatar, type AgentAvatarModel } from '../../agent-avatar-model.ts';
import { AgentAvatar } from '../AgentAvatar.tsx';
import { ProviderLogo } from '../ProviderLogo.tsx';
import { IconButton } from '../IconButton.tsx';
import { Icon } from '../Icon.tsx';

const ROW_HEIGHT = 40;

// The chat says in which place its agent lives.
type AvatarOf = (agentId: string, chatId: number) => AgentAvatarModel;

// Marks a chat that lives on the computer.
function PlaceMark({ chatId }: { chatId: number }) {
  return placeOfChat(chatId) === 'mac' ? <Icon name={icons.computer} size={14} color={colors.mutedForeground} /> : null;
}
const placeLabel = (chatId: number) => (placeOfChat(chatId) === 'mac' ? 'Bilgisayarda' : null);

export function SectionHeading({ children }: { children: string }) {
  return <View style={styles.headingSurface}><Text style={styles.heading}>{children}</Text></View>;
}

// Plain title rows, no timestamps: like ChatGPT's "Recents". The title travels
// with the route so the chat header does not wait for a second fetch.
export function chatHref(session: ChatSessionSummary): string {
  return `/sohbet/${session.id}?title=${encodeURIComponent(session.title)}`;
}

// Desktop SidebarChatLeading: the chat agent's avatar, clipped round, in the 16px brand slot; the provider logo otherwise.
export function SessionRow({ session, indented, active, onOpen, avatarOf }: {
  session: ChatSessionSummary; indented?: boolean; active: boolean; onOpen: (href: string) => void; avatarOf?: AvatarOf;
}) {
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  const status = activity.get(session.id) ?? 'idle';
  const avatar = chatRowAvatar(session.agentId, avatarOf && ((agentId) => avatarOf(agentId, session.id)));
  const logo = <ProviderLogo brand={session.brand} />;
  return <TouchableOpacity accessibilityRole="button" accessibilityLabel={[session.title, placeLabel(session.id), status === 'running' ? 'Çalışıyor' : status === 'awaiting' ? 'Onay bekliyor' : null].filter(Boolean).join(', ')} accessibilityState={{ selected: active }}
    style={[styles.row, styles.sessionRow, indented && styles.indented]} onPress={() => onOpen(chatHref(session))}>
    <View testID="chat-status-slot" style={styles.statusSlot}><ChatStatusIndicator status={status} decorative /></View>
    {avatar ? <AgentAvatar avatar={avatar} size={16} shape="circle" fallback={logo} /> : logo}
    <Text numberOfLines={1} style={[styles.rowTitle, styles.threadTitle, { color: active ? colors.foreground : colors.sidebarThreadRest }]}>{session.title}</Text>
    <PlaceMark chatId={session.id} />
  </TouchableOpacity>;
}

export function ProjectsHeading({ onCreate }: { onCreate: () => void }) {
  return <View style={[styles.headingSurface, styles.headingRow]}>
    <SectionHeading>Projeler</SectionHeading>
    <IconButton icon="Plus" label="Yeni proje" variant="plain" size={40} onPress={onCreate} />
  </View>;
}

// The row opens the project; the chevron alone expands its chats. The heading carries "+" so a first project can be
// made on an empty drawer.
export function ProjectsSection({ projects, pathname, onOpen, onCreate, showHeading = true, avatarOf }: {
  projects: SidebarGroups['projects']; pathname: string; onOpen: (href: string) => void; onCreate: () => void; showHeading?: boolean; avatarOf?: AvatarOf;
}) {
  const [open, setOpen] = useState<Record<number, boolean>>({});
  const activity = useSyncExternalStore(chatActivity.subscribe, chatActivity.getSnapshot);
  return <View style={showHeading && styles.section}>
    {showHeading && <ProjectsHeading onCreate={onCreate} />}
    {projects.map(({ project, sessions }) => {
      const counts = countChatActivity(sessions.map((session) => session.id), activity);
      const activityLabel = describeSessionActivity(counts);
      const expanded = open[project.id] === true;
      const active = pathname === `/proje/${project.id}`;
      const href = `/proje/${project.id}?name=${encodeURIComponent(project.name)}`;
      return <View key={project.id}>
        <View style={styles.row}>
          <TouchableOpacity accessibilityRole="button" accessibilityLabel={[project.name, activityLabel].filter(Boolean).join(', ')} accessibilityState={{ selected: active }} style={styles.projectMain} onPress={() => onOpen(href)}>
            <Icon name={icons.project} size={18} color={active ? colors.foreground : colors.sidebarNavRest} />
            <Text numberOfLines={1} style={[styles.rowTitle, styles.projectTitle, { color: active ? colors.foreground : colors.sidebarNavRest }]}>{project.name}</Text>
            <ProjectActivityBadge counts={counts} />
          </TouchableOpacity>
          {sessions.length > 0 && <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded }}
            accessibilityLabel={`${project.name} sohbetleri`} hitSlop={8} onPress={() => setOpen({ ...open, [project.id]: !expanded })}>
            <Icon name={expanded ? icons.expanded : icons.collapsed} size={16} color={active ? colors.foreground : colors.mutedForeground} />
          </TouchableOpacity>}
        </View>
        {expanded && sessions.map((session) => <SessionRow key={session.id} session={session} indented active={pathname === `/sohbet/${session.id}`} onOpen={onOpen} avatarOf={avatarOf} />)}
      </View>;
    })}
  </View>;
}

// Desktop app-sidebar.tsx:525-531: the heading only toggles the section.
export function ConversationsHeading({ expanded, onToggle }: {
  expanded: boolean; onToggle: () => void;
}) {
  return <TouchableOpacity accessibilityRole="button" accessibilityState={{ expanded }}
    accessibilityLabel="Sohbetler"
    onPress={onToggle} style={[styles.headingSurface, styles.conversationsHeading]}>
    <Text style={[styles.heading, styles.conversationsTitle]}>Sohbetler</Text>
    <Icon name={expanded ? icons.expanded : icons.collapsed} size={12} color={styles.conversationsTitle.color} />
  </TouchableOpacity>;
}

export function ConversationsSection({ loose, status, pathname, onOpen, onRetry, showHeading = true, expanded = true, avatarOf }: {
  loose: SidebarGroups['loose'];
  pathname: string;
  onOpen: (href: string) => void;
  status: SidebarStatus;
  onRetry: () => void;
  showHeading?: boolean;
  expanded?: boolean;
  avatarOf?: AvatarOf;
}) {
  return <View style={showHeading && styles.section}>
    {showHeading && <SectionHeading>Sohbetler</SectionHeading>}
    {expanded && (status === 'error' ? <View style={styles.errorRow}>
      <Text style={styles.empty}>Bağlanılamadı</Text>
      <IconButton icon={icons.refresh} label="Tekrar dene" variant="plain" size={36} onPress={onRetry} />
    </View> : status === 'loading' ? null
      : loose.length === 0 ? <Text style={styles.empty}>Henüz sohbet yok</Text>
        : loose.map((session) => <SessionRow key={session.id} session={session} active={pathname === `/sohbet/${session.id}`} onOpen={onOpen} avatarOf={avatarOf} />))}
  </View>;
}

// Chats whose title or messages match the search box; a message match shows its snippet with the match emphasized.
export function SearchResultsSection({ search, pathname, onOpen }: { search: ChatSearchState; pathname: string; onOpen: (href: string) => void }) {
  return <View style={styles.section}>
    <SectionHeading>Sohbetler</SectionHeading>
    {search.status === 'error' ? <Text style={styles.empty}>Arama yapılamadı</Text>
      : search.hits.length === 0 ? <Text style={styles.empty}>{search.status === 'ready' ? 'Sonuç yok' : 'Aranıyor'}</Text>
        : search.hits.map((hit) => <HitRow key={hit.id} hit={hit} active={pathname === `/sohbet/${hit.id}`} onOpen={onOpen} />)}
  </View>;
}

// Notes from the vault, shown only when the server searched it and found something. A row opens the note.
export function VaultResultsSection({ vault, onOpen }: { vault: VaultSearchState; onOpen: (href: string) => void }) {
  if (vault.status !== 'ready' || vault.result.hits.length === 0) return null;
  return <View style={styles.section}>
    <SectionHeading>Vault</SectionHeading>
    {vault.result.mode === 'keyword' && <Text style={styles.empty}>Yalnız kelime araması</Text>}
    {vault.result.hits.map((hit) => <TouchableOpacity key={hit.path} accessibilityRole="button" style={styles.hitRow} onPress={() => onOpen(`/not?yol=${encodeURIComponent(hit.path)}`)}>
      <Text numberOfLines={1} style={styles.rowTitle}>{hit.title}</Text>
      <Text numberOfLines={1} style={styles.snippet}>{hit.path}</Text>
      {hit.snippet !== '' && <Text numberOfLines={2} style={styles.snippet}>{hit.snippet}</Text>}
    </TouchableOpacity>)}
  </View>;
}

function HitRow({ hit, active, onOpen }: { hit: ChatSearchHit; active: boolean; onOpen: (href: string) => void }) {
  const parts = hit.match.kind === 'message' ? snippetParts(hit.match.snippet, hit.match.matchStart, hit.match.matchLength) : null;
  return <TouchableOpacity accessibilityRole="button" accessibilityState={{ selected: active }}
    style={styles.hitRow} onPress={() => onOpen(chatHref({ id: hit.id, title: hit.title, createdAt: hit.createdAt, chatProjectId: null, parentSessionId: null }))}>
    <View style={styles.hitTitle}>
      <Text numberOfLines={1} style={[styles.rowTitle, styles.threadTitle, { color: active ? colors.foreground : colors.sidebarThreadRest }]}>{hit.title}</Text>
      <PlaceMark chatId={hit.id} />
    </View>
    {parts && <Text numberOfLines={2} style={styles.snippet}>
      {parts.before}<Text style={styles.snippetMatch}>{parts.match}</Text>{parts.after}
    </Text>}
  </TouchableOpacity>;
}

const styles = StyleSheet.create({
  hitTitle: { flexDirection: 'row', alignItems: 'center', gap: spacing.sm },
  hitRow: { minHeight: ROW_HEIGHT, gap: 2, paddingHorizontal: spacing.lg, paddingVertical: spacing.sm, borderRadius: radius.lg },
  snippet: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  snippetMatch: { color: colors.foreground, ...sans(typography.fontWeight.semibold) },
  section: { marginTop: spacing['2xl'] },
  heading: {
    color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.base,
    paddingHorizontal: spacing.lg, marginBottom: spacing.xs,
  },
  // Desktop index.css:294-299: no darker band; opaque mobile surface also hides passing rows.
  headingSurface: { backgroundColor: colors.sidebar },
  conversationsHeading: { minHeight: ROW_HEIGHT, flexDirection: 'row', alignItems: 'center', gap: spacing.xs, paddingHorizontal: spacing.lg },
  // Desktop app-sidebar.tsx:222 (12/16, medium), index.css:302-304 (heading rest tone).
  conversationsTitle: { paddingHorizontal: 0, marginBottom: 0, fontSize: typography.fontSize.sm, lineHeight: 16, ...sans(typography.fontWeight.medium), color: colors.sidebarHeading },
  headingRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', paddingRight: spacing.sm },
  projectMain: { flex: 1, flexDirection: 'row', alignItems: 'center', gap: spacing.md, minHeight: ROW_HEIGHT },
  row: {
    minHeight: ROW_HEIGHT, flexDirection: 'row', alignItems: 'center', gap: spacing.md,
    paddingHorizontal: spacing.lg, borderRadius: radius.lg,
  },
  sessionRow: { gap: 4 },
  statusSlot: { width: 12, height: 12, flexShrink: 0, alignItems: 'center', justifyContent: 'center' },
  indented: { paddingLeft: spacing['3xl'] + spacing.lg },
  rowTitle: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.md },
  // Desktop app-sidebar.tsx:301 projects (14/20), :396,484 chats (14/18).
  projectTitle: { fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base, ...sans(typography.fontWeight.regular) },
  threadTitle: { fontSize: typography.fontSize.base, lineHeight: 18, ...sans(typography.fontWeight.regular) },
  empty: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingHorizontal: spacing.lg, paddingTop: spacing.sm },
  errorRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', paddingRight: spacing.sm },
});
