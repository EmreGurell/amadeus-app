import { useEffect, useState, useSyncExternalStore } from 'react';
import type { Agent, ChatSessionRecord, MobileConnectionConfig } from '../../domain/entities.ts';
import { recordNeedsBrandKind, resolveStoredAgentCheck, type StoredAgentCheck } from '../../application/chat-request.ts';
import { connectionKey } from '../../application/connection-key.ts';
import { loadNativeAgentCatalog, nativeAgentEfforts } from '../../application/native-agent-effort.ts';
import { isNativeBrand, loadNativeBrands, NATIVE_BRANDS_WAIT_MS, nativeBrandsSettled, subscribeNativeBrands } from '../../application/native-brands.ts';
import { container } from '../container.ts';

const UNKNOWN: StoredAgentCheck = { kind: 'unknown' };

// The levels the agent's model offers now, read from its account's list (desktop nativeAgentEfforts); [] for an agent
// that takes none (no account or model). Rejects when the accounts or the list cannot be read.
async function readAgentLevels(config: MobileConnectionConfig, agent: Agent): Promise<readonly string[]> {
  const accounts = await container.modelCatalog.accounts(config);
  const loaded = await loadNativeAgentCatalog(container.modelCatalog, config, agent, accounts);
  return nativeAgentEfforts(agent, accounts, loaded ? { [loaded.key]: loaded.catalog } : {}) ?? [];
}

// What a stored chat's agent effort is checked against (StoredAgentCheck), or null while it is still being found out.
// Only an agent chat with a stored effort waits (recordNeedsBrandKind): for the agent list (the caller's), the server's
// native brand list and, for an agent still native, its model's levels. One deadline (`timeoutMs`) covers all three,
// started once the stored chat is known; after it, whatever is known decides (resolveStoredAgentCheck). Every other chat
// gets its answer at once. The first answer for a chat stays: its session is built once from it.
export function useStoredAgentCheck(config: MobileConnectionConfig, record: ChatSessionRecord | null, agents: readonly Agent[],
  agentsStatus: 'loading' | 'ready' | 'error', timeoutMs = NATIVE_BRANDS_WAIT_MS): StoredAgentCheck | null {
  const server = connectionKey(config);
  const wait = record ? recordNeedsBrandKind(record) : false;
  const chatKey = `${server}\u0000${record?.id ?? ''}`;
  useEffect(() => { if (wait) void loadNativeBrands(container.providers, config); }, [wait, config.baseUrl, config.deviceToken]);
  const brandsSettled = useSyncExternalStore(subscribeNativeBrands, () => nativeBrandsSettled(config));
  const agent = !wait || agentsStatus !== 'ready' ? undefined : agents.find((candidate) => candidate.id === record?.agentId) ?? null;

  // The agent's runtime (brand, pinned account, model) is part of the key: an edited agent is read again.
  const levelsKey = wait && brandsSettled && agent && isNativeBrand(agent.brand)
    ? [chatKey, agent.id, agent.brand, agent.accountId ?? '', agent.model ?? ''].join('\u0000') : null;
  const [levels, setLevels] = useState<{ for: string; efforts: readonly string[] | null } | null>(null);
  useEffect(() => {
    if (!levelsKey || !agent) return undefined;
    let live = true;
    readAgentLevels(config, agent).then(
      (efforts) => { if (live) setLevels({ for: levelsKey, efforts }); },
      () => { if (live) setLevels({ for: levelsKey, efforts: null }); },
    );
    return () => { live = false; };
  }, [levelsKey]);

  const [timedOutFor, setTimedOutFor] = useState<string | null>(null);
  // The first answer for a chat, kept in state: setting it while rendering re-renders at once (React's derived-state
  // pattern), so the effect below sees `resolved` and clears the timer without any later render.
  const [latched, setLatched] = useState<{ for: string; check: StoredAgentCheck } | null>(null);
  const resolved = latched?.for === chatKey;
  // Not restarted as the lists come in: the wait is one bound in total, not one per list.
  useEffect(() => {
    if (!wait || resolved) return undefined;
    const timer = setTimeout(() => setTimedOutFor(chatKey), timeoutMs);
    return () => clearTimeout(timer);
  }, [wait, chatKey, timeoutMs, resolved]);

  if (!wait) return UNKNOWN;
  if (latched && latched.for === chatKey) return latched.check;
  const check = resolveStoredAgentCheck({
    agentsStatus, agent, brandsSettled,
    levels: levels && levels.for === levelsKey ? levels.efforts : undefined,
    timedOut: timedOutFor === chatKey,
  });
  if (check) setLatched({ for: chatKey, check });
  return check;
}
