import assert from 'node:assert/strict';
import test from 'node:test';
import { MAC_ORIGIN, appChatId, ownChatId, placeOfChat } from '../domain/places.ts';
import type { ChatSearchHit, MobileConnectionConfig } from '../domain/entities.ts';
import type { MacLink } from '../link/mac-link.ts';
import { chatsOfPlace, groupSidebar } from '../presentation/sidebar-model.ts';
import { createConnections } from './connections.ts';
import { searchPlaces } from './search-places.ts';

const server: MobileConnectionConfig = { baseUrl: 'https://server.example', deviceToken: 'amd_s', sessionId: 's' };
const link: MacLink = { serverUrl: 'https://server.example', hostId: 'ab12cd34', keyId: 'k', key: 'x', token: 'amd_m', deviceId: 'd1', name: 'Mac' };
function make(first: { server?: MobileConnectionConfig | null; mac?: MacLink | null } = {}) {
  const kept = { server: first.server === undefined ? server : first.server, mac: first.mac ?? null };
  const connections = createConnections(
    { load: async () => kept.server, save: async (config) => { kept.server = config; return config; }, clear: async () => { kept.server = null; } },
    { load: async () => kept.mac, save: async (next) => { kept.mac = next; }, clear: async () => { kept.mac = null; } },
  );
  return { kept, connections };
}

test('a computer is added, chosen and removed beside the server', async () => {
  const { kept, connections } = make();
  assert.equal(connections.get().server, undefined);
  await connections.load();
  connections.setActive('mac');
  assert.equal(connections.get().active, 'server');
  await connections.pairMac(link);
  connections.setActive('mac');
  const { macConfig, active } = connections.get();
  assert.equal(active, 'mac');
  assert.deepEqual(macConfig, { baseUrl: MAC_ORIGIN, deviceToken: 'amd_m', sessionId: 'mobile-mac-d1' });
  await connections.load();
  assert.equal(connections.get().macConfig, macConfig); // the same object: screens do not reload for nothing
  await connections.forgetMac();
  assert.deepEqual([connections.get().mac, connections.get().active, kept.mac, kept.server], [null, 'server', null, server]);
});

test('the computer goes with its server', async () => {
  const other = make({ server: { ...server, baseUrl: 'https://other.example' }, mac: link });
  await other.connections.load();
  assert.equal(other.connections.get().mac, null);
  const { kept, connections } = make({ mac: link });
  await connections.load();
  assert.equal(connections.get().mac?.name, 'Mac');
  await connections.forgetServer();
  assert.deepEqual(kept, { server: null, mac: null });
  assert.equal(connections.get().server, null);
});

test('chats with the same number stay apart, and a place shows its own only', () => {
  for (const id of [1, 999_999]) {
    assert.deepEqual([placeOfChat(appChatId('mac', id)), ownChatId(appChatId('mac', id))], ['mac', id]);
    assert.deepEqual([placeOfChat(appChatId('server', id)), ownChatId(appChatId('server', id))], ['server', id]);
  }
  const chat = (id: number, chatProjectId: number | null, createdAt: string) => ({ id, title: `${id}`, createdAt, chatProjectId, parentSessionId: null });
  const groups = groupSidebar(chatsOfPlace('mac', [chat(1, 7, '2027-01-01'), chat(2, null, '2027-01-03')]), [{ id: 7, name: 'P' }]);
  assert.deepEqual(groups.projects[0]!.sessions.map((row) => row.id), [appChatId('mac', 1)]);
  assert.deepEqual(groups.loose.map((row) => row.id), [appChatId('mac', 2)]);
});

test('the chosen place is there again at the next start, unless its computer is gone', async () => {
  let kept: string | null = null;
  const places = { load: async () => kept, save: async (place: string) => { kept = place; } };
  const start = (mac: MacLink | null) => createConnections({ load: async () => server, save: async (c) => c, clear: async () => {} },
    { load: async () => mac, save: async () => {}, clear: async () => {} }, places);
  const first = start(link);
  await first.load();
  first.setActive('mac');
  assert.equal(kept, 'mac');
  const [again, gone] = [start(link), start(null)];
  await again.load();
  await gone.load();
  assert.deepEqual([again.get().active, gone.get().active], ['mac', 'server']);
});

test('search asks both; a silent or failing computer does not hurt it', async () => {
  const mac: MobileConnectionConfig = { ...server, baseUrl: MAC_ORIGIN };
  const hit = (id: number, createdAt: string): ChatSearchHit => ({ id, title: 't', brand: 'claude', createdAt, match: { kind: 'title', role: null, snippet: '', matchStart: 0, matchLength: 0 } });
  const ids = async (search: (at: MobileConnectionConfig) => Promise<ChatSearchHit[]>) => (await searchPlaces(server, mac, search, 5)).map((row) => row.id);
  assert.deepEqual(await ids(async (at) => [hit(1, at === mac ? '2027-01-02' : '2027-01-01')]), [appChatId('mac', 1), 1]);
  assert.deepEqual(await ids(async (at) => { if (at === mac) throw new Error('x'); return [hit(1, 'a')]; }), [1]);
  assert.deepEqual(await ids((at) => (at === mac ? new Promise(() => {}) : Promise.resolve([hit(1, 'a')]))), [1]);
  await assert.rejects(ids(async (at) => { if (at === server) throw new Error('x'); return []; }));
});
