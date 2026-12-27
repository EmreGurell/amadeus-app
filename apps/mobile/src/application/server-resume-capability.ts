import { SERVER_RESUME_CAPABILITY, type GatewayMeta } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';

// Whether the paired server's gateway owns automatic resume (its /v1/meta announces chat.resume, VPS-1b). The phone
// always talks to one server; the answer is kept per address. The same rules as the desktop's per-server cache
// (chat-resume-server.ts ensureServerOwnsResume): only a valid meta changes what is known; an unreadable one (no
// answer, an error, an old gateway without the route, a body that is not a meta) counts as "no" while nothing better
// is known, but a server that once said yes keeps it (a short outage must not take the card back to "no automatic
// resume"). A known answer is asked again after five minutes, a failed read after thirty seconds.

export const CAPABILITY_TTL_MS = 5 * 60_000;
export const CAPABILITY_RETRY_MS = 30_000;

interface Entry { owns: boolean; checked: boolean; checkedAt: number; failed: boolean; pending?: Promise<boolean> }

export interface ServerResumeCapability {
  /** Known now, without asking: true only when the server said yes. */
  owns(config: MobileConnectionConfig): boolean;
  /** Whether an answer is known (yes or no). */
  known(config: MobileConnectionConfig): boolean;
  /** Reads the meta when the known answer is old (one request at a time). */
  ensure(config: MobileConnectionConfig): Promise<boolean>;
  /** A meta read elsewhere (the compatibility check): taken as an answer, no request more. Null is a failed read. */
  note(config: MobileConnectionConfig, meta: GatewayMeta | null): void;
  subscribe(listener: () => void): () => void;
}

export function createServerResumeCapability(deps: {
  fetchMeta: (config: MobileConnectionConfig) => Promise<GatewayMeta | null>;
  now?: () => number;
}): ServerResumeCapability {
  const now = deps.now ?? Date.now;
  const entries = new Map<string, Entry>();
  const listeners = new Set<() => void>();
  const keyOf = (config: MobileConnectionConfig) => config.baseUrl.replace(/\/+$/, '');
  const changed = () => { for (const listener of [...listeners]) listener(); };

  function record(key: string, meta: GatewayMeta | null | undefined): boolean {
    const before = entries.get(key);
    const failed = !meta;
    const owns = meta ? meta.capabilities.includes(SERVER_RESUME_CAPABILITY) : before?.owns === true;
    entries.set(key, { owns, failed, checked: true, checkedAt: now() });
    if (!before?.checked || before.owns !== owns) changed();
    return owns;
  }

  return {
    owns: (config) => entries.get(keyOf(config))?.owns === true,
    known: (config) => entries.get(keyOf(config))?.checked === true,
    ensure(config) {
      const key = keyOf(config);
      const entry = entries.get(key);
      if (entry?.pending) return entry.pending;
      if (entry?.checked && now() - entry.checkedAt < (entry.failed ? CAPABILITY_RETRY_MS : CAPABILITY_TTL_MS)) {
        return Promise.resolve(entry.owns);
      }
      const pending = deps.fetchMeta(config).then((meta) => record(key, meta), () => record(key, null));
      entries.set(key, { owns: entry?.owns ?? false, failed: entry?.failed ?? false, checked: entry?.checked ?? false,
        checkedAt: entry?.checkedAt ?? 0, pending });
      return pending;
    },
    note(config, meta) {
      const key = keyOf(config);
      if (entries.get(key)?.pending) return;
      record(key, meta);
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
