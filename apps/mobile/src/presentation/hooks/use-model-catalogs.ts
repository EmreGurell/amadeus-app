import { useCallback, useRef, useState } from 'react';
import type { Agent, BrandAccount, MobileConnectionConfig, ModelCatalog } from '../../domain/entities.ts';
import { firstActiveAccount } from '../../application/chat-target.ts';
import { connectionKey } from '../../application/connection-key.ts';
import { loadNativeAgentCatalog, nativeAgentCatalogKey } from '../../application/native-agent-effort.ts';
import { HttpStatusError } from '../../data/http-client.ts';
import { container } from '../container.ts';

export type CatalogStatus = 'idle' | 'loading' | 'ready' | 'error' | 'session-invalid';

// Everything read from one paired server. Another server (another address or device token) starts from nothing: its
// accounts and lists are not this one's, even under the same brand and account ids.
interface ServerData {
  server: string;
  accounts: BrandAccount[] | null;
  accountsFailed: boolean;
  catalogs: Record<string, ModelCatalog>;
  status: Record<string, CatalogStatus>;
  // Native agents' lists, per brand and account (accountCatalogKey); kept apart from the brand tabs' catalogs so the
  // Claude / Codex picker reads exactly what it read before.
  agentCatalogs: Record<string, ModelCatalog>;
}
const emptyData = (server: string): ServerData => ({ server, accounts: null, accountsFailed: false, catalogs: {}, status: {}, agentCatalogs: {} });

// In-flight requests and what was already loaded, for one server.
interface ServerRequests {
  server: string;
  accounts: Promise<BrandAccount[]> | null;
  inFlight: Set<string>;
  agentLoaded: Set<string>;
  agentInFlight: Set<string>;
}
const emptyRequests = (server: string): ServerRequests => ({ server, accounts: null, inFlight: new Set(), agentLoaded: new Set(), agentInFlight: new Set() });

// Accounts and per-brand model catalogs, read the first time the model picker or the
// effort menu needs them (not on every chat open) and kept for the screen's lifetime, per paired server.
export function useModelCatalogs(config: MobileConnectionConfig) {
  const server = connectionKey(config);
  // The server the screen shows now; an answer that comes back for another one is dropped, not written.
  const live = useRef(server);
  live.current = server;
  const requestsRef = useRef<ServerRequests>(emptyRequests(server));
  if (requestsRef.current.server !== server) requestsRef.current = emptyRequests(server);
  // A callback made for another server (an older render's) finds no requests and does nothing.
  const requestsFor = (forConfig: MobileConnectionConfig): ServerRequests | null =>
    requestsRef.current.server === connectionKey(forConfig) ? requestsRef.current : null;
  // Until the new server's first answer is written, its (stable) empty data is shown, never the previous server's.
  const blank = useRef<ServerData>(emptyData(server));
  if (blank.current.server !== server) blank.current = emptyData(server);
  const [stored, setStored] = useState<ServerData>(blank.current);
  const data = stored.server === server ? stored : blank.current;

  // Writes into `forServer`'s data only while it is still the live server (a late answer from the previous one is lost).
  const update = useCallback((forServer: string, change: (current: ServerData) => ServerData) => {
    if (live.current !== forServer) return;
    setStored((current) => change(current.server === forServer ? current : emptyData(forServer)));
  }, []);

  const loadAccounts = useCallback((): Promise<BrandAccount[]> => {
    const requests = requestsFor(config);
    if (!requests) return Promise.reject(new Error('Eşleşilen sunucu değişti'));
    if (!requests.accounts) {
      requests.accounts = container.modelCatalog.accounts(config)
        .then((next) => { update(requests.server, (current) => ({ ...current, accounts: next, accountsFailed: false })); return next; })
        .catch((error: unknown) => { requests.accounts = null; throw error; });
    }
    return requests.accounts;
  }, [config.baseUrl, config.deviceToken, update]);

  const ensure = useCallback((brand: string) => {
    const requests = requestsFor(config);
    if (!requests || requests.inFlight.has(brand)) return;
    const forServer = requests.server;
    requests.inFlight.add(brand);
    update(forServer, (current) => ({ ...current, status: { ...current.status, [brand]: 'loading' } }));
    loadAccounts()
      .then(async (all) => {
        const account = firstActiveAccount(all, brand);
        if (!account) throw new Error('Etkin hesap yok');
        const catalog = await container.modelCatalog.models(config, brand, account.id);
        update(forServer, (current) => ({ ...current, catalogs: { ...current.catalogs, [brand]: catalog }, status: { ...current.status, [brand]: 'ready' } }));
      })
      .catch((error: unknown) => {
        const failed: CatalogStatus = error instanceof HttpStatusError && error.status === 409 ? 'session-invalid' : 'error';
        update(forServer, (current) => ({ ...current, status: { ...current.status, [brand]: failed } }));
      })
      .finally(() => { requests.inFlight.delete(brand); });
  }, [config.baseUrl, config.deviceToken, loadAccounts, update]);

  // A native agent's efforts come from its model's entry (H3.6d). A failed read leaves no list (no effort choice) and is
  // tried again the next time the agent is chosen.
  const ensureAgent = useCallback((agent: Agent) => {
    const requests = requestsFor(config);
    if (!requests) return;
    const forServer = requests.server;
    loadAccounts()
      .then((all) => {
        const key = nativeAgentCatalogKey(agent, all);
        if (!key || requests.agentLoaded.has(key) || requests.agentInFlight.has(key)) return;
        requests.agentInFlight.add(key);
        return loadNativeAgentCatalog(container.modelCatalog, config, agent, all)
          .then((loaded) => {
            if (!loaded || live.current !== forServer) return;
            requests.agentLoaded.add(loaded.key);
            update(forServer, (current) => ({ ...current, agentCatalogs: { ...current.agentCatalogs, [loaded.key]: loaded.catalog } }));
          })
          .finally(() => { requests.agentInFlight.delete(key); });
      })
      .catch(() => { console.warn('Ajanın model listesi yüklenemedi; efor seçimi gösterilmiyor.'); });
  }, [config.baseUrl, config.deviceToken, loadAccounts, update]);

  // The brand list needs the accounts alone (which brands have a signed-in account).
  const ensureAccounts = useCallback(() => {
    const requests = requestsFor(config);
    if (!requests) return;
    const forServer = requests.server;
    update(forServer, (current) => ({ ...current, accountsFailed: false }));
    loadAccounts().catch(() => { update(forServer, (current) => ({ ...current, accountsFailed: true })); });
  }, [config.baseUrl, config.deviceToken, loadAccounts, update]);

  return {
    accounts: data.accounts, accountsFailed: data.accountsFailed, catalogs: data.catalogs, status: data.status,
    ensure, ensureAccounts, agentCatalogs: data.agentCatalogs, ensureAgent,
  };
}
