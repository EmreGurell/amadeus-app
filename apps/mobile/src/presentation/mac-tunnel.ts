import { getRandomBytes } from 'expo-crypto';
import { AppState, Platform } from 'react-native';
import { setMacRequest } from '../data/app-fetch.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { fromBase64Url, macLinkFromAnswer, sameServer, type MacInvite } from '../link/mac-link.ts';
import { Tunnel, type LinkSocket } from '../link/tunnel.ts';
import type { Connections } from '../application/connections.ts';

// React Native's WebSocket takes request headers as a third argument; the web's type does not know it.
const NativeSocket = WebSocket as unknown as new (url: string, protocols: undefined, options: { headers: Record<string, string> }) => LinkSocket;

const tunnelTo = (server: MobileConnectionConfig, peer: { hostId: string; keyId: string; key: string }) => new Tunnel({
  relayUrl: `${server.baseUrl.replace(/^http/, 'ws')}/link/phone/${peer.hostId}`, serverToken: server.deviceToken,
  hostId: peer.hostId, keyId: peer.keyId, key: fromBase64Url(peer.key),
  openSocket: (url, headers) => new NativeSocket(url, undefined, { headers }), randomBytes: getRandomBytes,
});

// iOS stops a sleeping app's socket without telling it; after this long away it is not trusted.
const STALE_AFTER_MS = 20_000;

// Keeps the one line to the paired computer; it opens with the first request.
export function bindMacTunnel(connections: Connections): void {
  let tunnel: Tunnel | null = null;
  let bound = '';
  const sync = () => {
    const { server, mac } = connections.get();
    const next = server && mac ? [server.baseUrl, server.deviceToken, mac.hostId, mac.keyId].join('|') : '';
    if (next === bound) return;
    bound = next;
    tunnel?.close();
    const line = server && mac ? tunnelTo(server, mac) : null;
    tunnel = line;
    setMacRequest(line && ((path, init) => line.request(path, init)));
  };
  connections.subscribe(sync);
  sync();
  let away: number | null = null;
  AppState.addEventListener('change', (state) => {
    if (state === 'background') away = Date.now();
    else if (state === 'active') {
      if (away !== null && Date.now() - away > STALE_AFTER_MS) tunnel?.close();
      away = null;
    }
  });
}

// The code on the computer's screen opens the link once, for this request only; the computer answers with the phone's own key.
export async function pairWithMac(connections: Connections, invite: MacInvite): Promise<void> {
  const { server } = connections.get();
  if (!server || !sameServer(server.baseUrl, invite.serverUrl)) throw new Error('Telefon ve bilgisayar aynı sunucuya bağlı olmalı.');
  const tunnel = tunnelTo(server, invite);
  try {
    const android = Platform.OS === 'android';
    const response = await tunnel.request('/link/pair', {
      method: 'POST', headers: { 'content-type': 'application/json' },
      body: new TextEncoder().encode(JSON.stringify({ name: android ? 'Android' : 'iPhone', platform: android ? 'android' : 'ios' })),
    });
    const link = response.ok ? macLinkFromAnswer(invite, await response.json()) : null;
    if (!link) throw new Error('Kod kullanılmış ya da süresi dolmuş. Bilgisayarında yeni kod oluştur.');
    await connections.pairMac(link);
  } finally { tunnel.close(); }
}
