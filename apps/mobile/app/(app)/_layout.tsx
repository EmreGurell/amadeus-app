import { Redirect, Stack, usePathname, useRouter } from 'expo-router';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import type { ChatSessionSummary } from '../../src/domain/entities.ts';
import { ownChatId } from '../../src/domain/places.ts';
import { ChatSheet } from '../../src/presentation/components/ChatSheet.tsx';
import { ProjectFormSheet } from '../../src/presentation/components/ProjectFormSheet.tsx';
import { searchPlaces } from '../../src/application/search-places.ts';
import { archiveChats, deleteChats } from '../../src/presentation/chat-actions.ts';
import { connections, container, unread } from '../../src/presentation/container.ts';
import { SidebarContext } from '../../src/presentation/sidebar-context.ts';
import { AppDrawer } from '../../src/presentation/components/AppDrawer.tsx';
import { Header } from '../../src/presentation/components/Header.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { GatewayCompatBanner, GatewayCompatBlock } from '../../src/presentation/components/GatewayCompatNotice.tsx';
import { useGatewayCompat } from '../../src/presentation/hooks/use-gateway-compat.ts';
import { Sidebar } from '../../src/presentation/components/sidebar/Sidebar.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useSidebarData } from '../../src/presentation/hooks/use-sidebar-data.ts';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { archivedChats, chatsOfPlace, groupSidebar } from '../../src/presentation/sidebar-model.ts';
import { startPushRegistration } from '../../src/presentation/push.ts';
import { colors } from '../../src/presentation/theme.ts';

// The bottom menu's places and the search page change in place; only pages that open from a row slide in.
const STILL = ['projeler', 'ajanlar', 'otomasyonlar', 'sohbetler'];

export default function AppLayout() {
  const insets = useSafeAreaInsets();
  const { config, server, mac, macConfig, active } = useConnectionConfig();
  const router = useRouter();
  const pathname = usePathname();
  const onServer = useSidebarData(server ?? null);
  const onMac = useSidebarData(macConfig);
  const sidebar = active === 'mac' ? onMac : onServer;
  const [creating, setCreating] = useState(false);
  const gateway = useGatewayCompat(server);
  const [compatDismissed, setCompatDismissed] = useState(false);
  useEffect(() => (server ? startPushRegistration(server) : undefined), [server]);
  const chats = useMemo(() => chatsOfPlace(active, sidebar.sessions), [active, sidebar.sessions]);
  const groups = useMemo(() => groupSidebar(chats, sidebar.projects), [chats, sidebar.projects]);
  const archived = useMemo(() => archivedChats(chats), [chats]);
  const [menu, setMenu] = useState<{ chat: ChatSessionSummary; y?: number; after?: () => void; pick?: () => void; rename?: boolean; open: boolean } | null>(null);
  const chatMenu = useCallback((chat: ChatSessionSummary, y: number, after?: () => void) => setMenu({ chat, y, after, open: true }), []);
  const pickMenu = useCallback((chat: ChatSessionSummary, y: number, pick: () => void) => setMenu({ chat, y, pick, open: true }), []);
  const refresh = useCallback(() => { void onServer.refresh(); void onMac.refresh(); }, [onServer.refresh, onMac.refresh]);

  // Stable, so the drawer's search effect does not restart on every render.
  const onSearch = useCallback((query: string, signal: AbortSignal) => server ? searchPlaces(server, macConfig, (at) => container.chatSearch.search(at, query, signal)) : Promise.resolve([]), [server, macConfig]);
  const onVaultSearch = useCallback((query: string, signal: AbortSignal) => config ? container.vaultSearch.search(config, query, signal) : Promise.resolve(null), [config]);
  const createProject = useCallback(() => setCreating(true), []);
  const status = sidebar.status;
  const sidebarActions = useMemo(() => ({ refresh, groups, archived, chatMenu, status, createProject, onSearch, onVaultSearch }), [refresh, groups, archived, chatMenu, status, createProject, onSearch, onVaultSearch]);
  if (config === undefined) {
    return <Screen><Header /></Screen>;
  }
  if (!server || !config) return <Redirect href="/pairing" />;
  const compat = gateway.check?.status === 'reachable' ? gateway.check.compat : null;
  if (compat?.level === 'block') return <GatewayCompatBlock compat={compat} busy={gateway.busy} onRetry={() => void gateway.retry()} />;

  // Several chats went away: the lists are read again, and a fresh chat takes the place of one that was on screen.
  const gone = async (ids: number[], work: Promise<number[] | null>) => {
    const kept = await work;
    if (!kept) return null;
    refresh();
    if (ids.some((id) => !kept.includes(id) && pathname === `/sohbet/${id}`)) router.dismissTo(`/?fresh=${Date.now()}` as never);
    return kept;
  };
  return <AppDrawer
    onOpened={refresh}
    renderSidebar={(close) => <Sidebar
        pathname={pathname} groups={groups} status={status} avatarOf={(agentId) => avatarFor({ agents: sidebar.agents, config, agentId })}
        onRetry={refresh} onChatMenu={pickMenu} onRename={(chat) => setMenu({ chat, rename: true, open: true })} onMarkUnread={unread.markUnread}
        onArchive={(ids) => gone(ids, archiveChats(config, ids))} onDelete={(ids) => gone(ids, deleteChats(config, ids))} archivedCount={archived.length}
        onClose={close}
        onCreateProject={() => { close(); createProject(); }}
        places={mac ? { active, computerName: mac.name, computerAway: onMac.status === 'error', onChange: (place) => {
          if (place === active) return;
          connections.setActive(place);
          // The screen underneath may show a project or a note the other place does not have.
          router.dismissTo(`/?fresh=${Date.now()}` as never);
        } } : undefined}
        // "/" always starts a fresh conversation, even when the start screen is already showing one.
        onNavigate={(href) => {
          close();
          if (href === '/') router.dismissTo(`/?fresh=${Date.now()}` as never);
          else router.navigate(href as never);
        }}
      />}
  >
    <SidebarContext.Provider value={sidebarActions}>
      {menu && <ChatSheet visible={menu.open} onClose={() => setMenu({ ...menu, open: false })} config={config} title={menu.chat.title}
        chat={{ ...menu.chat, id: ownChatId(menu.chat.id) }} at={menu.y} start={menu.rename ? 'rename' : 'menu'} onPick={menu.pick} onMoved={menu.after} onRenamed={menu.after}
        onGone={() => {
          menu.after?.();
          // The chat under the side menu went away: a fresh one takes its place.
          if (pathname === `/sohbet/${menu.chat.id}`) router.dismissTo(`/?fresh=${Date.now()}` as never);
        }} />}
      <ProjectFormSheet visible={creating} title="Yeni proje" submitLabel="Oluştur" initial={{ name: '', instructions: '' }}
        onClose={() => setCreating(false)}
        onSubmit={async (values) => {
          const project = await container.chatProjects.create(config, values);
          setCreating(false);
          refresh();
          router.navigate(`/proje/${project.id}?name=${encodeURIComponent(project.name)}` as never);
        }} />
      <View style={{ flex: 1 }}>
        <Stack screenOptions={{ headerShown: false, contentStyle: { backgroundColor: colors.background } }}>
          {STILL.map((name) => <Stack.Screen key={name} name={name} options={{ animation: 'none' }} />)}
        </Stack>
        {compat?.level === 'warn' && !compatDismissed && <View pointerEvents="box-none" style={{ position: 'absolute', left: 12, right: 12, top: insets.top + 62 }}>
          <GatewayCompatBanner compat={compat} onDismiss={() => setCompatDismissed(true)} />
        </View>}
      </View>
    </SidebarContext.Provider>
  </AppDrawer>;
}
