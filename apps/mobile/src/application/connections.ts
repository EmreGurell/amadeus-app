import { MAC_ORIGIN, type Place } from '../domain/places.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ConnectionConfigStore } from '../domain/repositories.ts';
import { sameServer, type MacLink } from '../link/mac-link.ts';

export interface MacLinkStore {
  load(): Promise<MacLink | null>;
  save(link: MacLink): Promise<void>;
  clear(): Promise<void>;
}

export interface ConnectionsState {
  // undefined: the keychain is still being read; null: not paired.
  server: MobileConnectionConfig | null | undefined;
  mac: MacLink | null;
  // The computer as a place to send the same requests to (domain/places.ts).
  macConfig: MobileConnectionConfig | null;
  // Where new chats start and whose bots, projects and notes are shown.
  active: Place;
}

// The app's one copy of what the phone is paired with; every screen reads this, none reads the keychain itself.
export interface PlaceStore {
  load(): Promise<string | null>;
  save(place: Place): Promise<void>;
}

export function createConnections(servers: ConnectionConfigStore, macs: MacLinkStore, places?: PlaceStore) {
  let state: ConnectionsState = { server: undefined, mac: null, macConfig: null, active: 'server' };
  const listeners = new Set<() => void>();
  const put = (server: ConnectionsState['server'], link: MacLink | null, active: Place) => {
    // The computer is reached through the server it was paired over, and no other.
    const mac = server && link && sameServer(link.serverUrl, server.baseUrl) ? link : null;
    const macConfig = !mac ? null : state.mac?.token === mac.token ? state.macConfig
      : { baseUrl: MAC_ORIGIN, deviceToken: mac.token, sessionId: `mobile-mac-${mac.deviceId}` };
    state = { server, mac, macConfig, active: mac ? active : 'server' };
    for (const listener of [...listeners]) listener();
  };
  return {
    get: () => state,
    subscribe(listener: () => void) { listeners.add(listener); return () => { listeners.delete(listener); }; },
    async load(): Promise<void> {
      const [server, mac, place] = await Promise.all([servers.load().catch(() => null), macs.load().catch(() => null), places?.load().catch(() => null)]);
      put(server, mac, place === 'mac' ? 'mac' : state.active);
    },
    async pairMac(link: MacLink): Promise<void> {
      await macs.save(link);
      put(state.server, link, state.active);
    },
    async forgetMac(): Promise<void> {
      await macs.clear();
      put(state.server, null, 'server');
    },
    async forgetServer(): Promise<void> {
      await Promise.all([servers.clear(), macs.clear()]);
      put(null, null, 'server');
    },
    setActive(place: Place): void {
      if (place === state.active) return;
      put(state.server, state.mac, place);
      void places?.save(state.active).catch(() => {});
    },
  };
}
export type Connections = ReturnType<typeof createConnections>;
