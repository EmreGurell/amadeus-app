import { Redirect, Stack, usePathname, useRouter } from 'expo-router';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { View } from 'react-native';
import { ProjectFormSheet } from '../../src/presentation/components/ProjectFormSheet.tsx';
import { searchPlaces } from '../../src/application/search-places.ts';
import { placeOfChat } from '../../src/domain/places.ts';
import { connections, container } from '../../src/presentation/container.ts';
import { SidebarContext } from '../../src/presentation/sidebar-context.ts';
import { AppDrawer } from '../../src/presentation/components/AppDrawer.tsx';
import { Header } from '../../src/presentation/components/Header.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { GatewayCompatBanner, GatewayCompatBlock } from '../../src/presentation/components/GatewayCompatNotice.tsx';
import { useGatewayCompat } from '../../src/presentation/hooks/use-gateway-compat.ts';
import { Sidebar } from '../../src/presentation/components/sidebar/Sidebar.tsx';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useSidebarData } from '../../src/presentation/hooks/use-sidebar-data.ts';
import { chatsOfPlaces, groupSidebar } from '../../src/presentation/sidebar-model.ts';
import { avatarFor } from '../../src/presentation/agent-avatar-model.ts';
import { startPushRegistration } from '../../src/presentation/push.ts';
import { colors } from '../../src/presentation/theme.ts';

export default function AppLayout() {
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
  const groups = useMemo(() => groupSidebar(chatsOfPlaces(active, { server: onServer.sessions, mac: onMac.sessions }), sidebar.projects),
    [active, onServer.sessions, onMac.sessions, sidebar.projects]);
  const refresh = useCallback(() => { void onServer.refresh(); void onMac.refresh(); }, [onServer.refresh, onMac.refresh]);

  // Stable, so the drawer's search effect does not restart on every render.
  const onSearch = useCallback((query: string, signal: AbortSignal) => server ? searchPlaces(server, macConfig, (at) => container.chatSearch.search(at, query, signal)) : Promise.resolve([]), [server, macConfig]);
  const onVaultSearch = useCallback((query: string, signal: AbortSignal) => config ? container.vaultSearch.search(config, query, signal) : Promise.resolve(null), [config]);
  const sidebarActions = useMemo(() => ({ refresh }), [refresh]);
  if (config === undefined) {
    return <Screen><Header /></Screen>;
  }
  if (!server || !config) return <Redirect href="/pairing" />;
  const compat = gateway.check?.status === 'reachable' ? gateway.check.compat : null;
  if (compat?.level === 'block') return <GatewayCompatBlock compat={compat} busy={gateway.busy} onRetry={() => void gateway.retry()} />;

  return <AppDrawer
    onOpened={refresh}
    renderSidebar={(close) => <>
      <Sidebar
        pathname={pathname} groups={groups} status={sidebar.status}
        onRetry={refresh}
        onClose={close}
        onCreateProject={() => setCreating(true)}
        onSearch={onSearch}
        onVaultSearch={onVaultSearch}
        avatarOf={(agentId, chatId) => placeOfChat(chatId) === 'mac' && macConfig ? avatarFor({ agents: onMac.agents, config: macConfig, agentId })
          : avatarFor({ agents: onServer.agents, config: server, agentId })}
        places={mac ? { active, computerName: mac.name, computerAway: onMac.status === 'error', onChange: (place) => {
          if (place === active) return;
          connections.setActive(place);
          // The screen underneath may show a project or a note the other place does not have.
          router.navigate(`/?fresh=${Date.now()}` as never);
        } } : undefined}
        // "/" always starts a fresh conversation, even when the start screen is already showing one.
        onNavigate={(href) => { close(); router.navigate((href === '/' ? `/?fresh=${Date.now()}` : href) as never); }}
      />
      <ProjectFormSheet visible={creating} title="Yeni proje" submitLabel="Oluştur" initial={{ name: '', instructions: '' }}
        onClose={() => setCreating(false)}
        onSubmit={async (values) => {
          const project = await container.chatProjects.create(config, values);
          setCreating(false);
          refresh();
          close();
          router.navigate(`/proje/${project.id}?name=${encodeURIComponent(project.name)}` as never);
        }} />
    </>}
  >
    <SidebarContext.Provider value={sidebarActions}>
      <View style={{ flex: 1 }}>
        {compat?.level === 'warn' && !compatDismissed && <GatewayCompatBanner compat={compat} onDismiss={() => setCompatDismissed(true)} />}
        <Stack screenOptions={{ headerShown: false, contentStyle: { backgroundColor: colors.background } }} />
      </View>
    </SidebarContext.Provider>
  </AppDrawer>;
}
