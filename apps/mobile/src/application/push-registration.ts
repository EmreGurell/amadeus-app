import type { MobileConnectionConfig } from '../domain/entities.ts';

// H7.3b-2: gives the server this phone's APNs token so it can wake the phone when the app is not running. The token is
// a secret of the device: it is sent only to the paired server, kept nowhere here (only a digest to tell "same as last
// time"), and never logged. Every failure is silent; the next app open tries again.

export type PushEnvironment = 'sandbox' | 'production';

export interface PushTokenInput { provider: 'apns'; environment: PushEnvironment; token: string }

export interface PushRegistrarPorts {
  // The current permission, WITHOUT asking: the person is asked elsewhere, when they send a message.
  permissionGranted(): Promise<boolean>;
  // The APNs device token as hex; null where there is none (simulator, no entitlement).
  deviceToken(): Promise<string | null>;
  // Which APNs server this build's token belongs to; null when unknown.
  environment(): Promise<PushEnvironment | null>;
  put(config: MobileConnectionConfig, input: PushTokenInput): Promise<void>;
  remove(config: MobileConnectionConfig): Promise<void>;
  sentDigest: { load(): Promise<string | null>; save(value: string | null): Promise<void> };
  // A removal the server has not confirmed yet. It holds the pairing's own credential (never the APNs token), the same
  // secret the connection store keeps, so the retry can still authorize after the pairing is gone.
  pendingRemoval: { load(): Promise<PendingRemoval | null>; save(value: PendingRemoval | null): Promise<void> };
  now?: () => number;
}

export interface PendingRemoval { config: MobileConnectionConfig; at: number }

export type PushRegistration = 'registered' | 'unchanged' | 'no_permission' | 'unsupported' | 'removal_pending' | 'stopped' | 'failed';

export interface PushRegistrar {
  sync(config: MobileConnectionConfig): Promise<PushRegistration>;
  tokenChanged(config: MobileConnectionConfig, token: string): Promise<PushRegistration>;
  unregister(config: MobileConnectionConfig): Promise<void>;
}

// A kept removal is dropped after this long: it must not keep a credential the person thought they removed for good.
const PENDING_MAX_AGE_MS = 7 * 24 * 3600 * 1000;

// The server answered and refused the credential: the device was revoked, and revoking drops its push token on the
// server (DevicesService.revoke), so there is nothing left to remove.
function credentialGone(error: unknown): boolean {
  const status = (error as { status?: unknown } | null)?.status;
  return status === 401 || status === 403 || status === 404;
}

const HEX_TOKEN = /^(?:[0-9a-f]{2}){32,100}$/;

// Not a security hash: it only tells "the same as last time". cyrb53 over the server, the pairing, the environment and
// the token, so a new pairing or server sends again.
function digestOf(text: string): string {
  let h1 = 0xdeadbeef;
  let h2 = 0x41c6ce57;
  for (let i = 0; i < text.length; i += 1) {
    const code = text.charCodeAt(i);
    h1 = Math.imul(h1 ^ code, 2654435761);
    h2 = Math.imul(h2 ^ code, 1597334677);
  }
  h1 = Math.imul(h1 ^ (h1 >>> 16), 2246822507) ^ Math.imul(h2 ^ (h2 >>> 13), 3266489909);
  h2 = Math.imul(h2 ^ (h2 >>> 16), 2246822507) ^ Math.imul(h1 ^ (h1 >>> 13), 3266489909);
  return (4294967296 * (2097151 & h2) + (h1 >>> 0)).toString(36);
}

export function createPushRegistrar(ports: PushRegistrarPorts): PushRegistrar {
  // One call at a time: a token event landing during a sync must not send the same token twice.
  let queue: Promise<unknown> = Promise.resolve();
  function serial<T>(work: () => Promise<T>): Promise<T> {
    const next = queue.then(work, work);
    queue = next.catch(() => undefined);
    return next;
  }

  // Counts the times the pairing was left. A call that began before that must not register afterwards (a token change
  // queued behind the removal would put the token back on the server).
  let epoch = 0;
  const now = ports.now ?? Date.now;

  // Tries the kept removal. True when none is left that concerns `baseUrl`.
  async function settlePending(baseUrl: string): Promise<boolean> {
    const pending = await ports.pendingRemoval.load();
    if (!pending) return true;
    if (now() - pending.at > PENDING_MAX_AGE_MS) { await ports.pendingRemoval.save(null); return true; }
    try {
      await ports.remove(pending.config);
    } catch (error) {
      if (!credentialGone(error)) return pending.config.baseUrl !== baseUrl;
    }
    await ports.pendingRemoval.save(null);
    return true;
  }

  async function register(config: MobileConnectionConfig, given: string | undefined, mine: number): Promise<PushRegistration> {
    try {
      if (!(await settlePending(config.baseUrl))) return 'removal_pending';
      if (mine !== epoch) return 'stopped';
      if (!(await ports.permissionGranted())) return 'no_permission';
      const raw = given ?? await ports.deviceToken();
      const token = typeof raw === 'string' ? raw.toLowerCase() : '';
      const environment = HEX_TOKEN.test(token) ? await ports.environment() : null;
      if (!environment) return 'unsupported';
      const digest = digestOf(`${config.baseUrl}\n${config.sessionId}\n${environment}\n${token}`);
      if ((await ports.sentDigest.load()) === digest) return 'unchanged';
      if (mine !== epoch) return 'stopped';
      await ports.put(config, { provider: 'apns', environment, token });
      await ports.sentDigest.save(digest);
      return 'registered';
    } catch {
      // The message could carry the token; nothing of it is kept. The next open tries again.
      return 'failed';
    }
  }

  return {
    sync: (config) => { const mine = epoch; return serial(() => register(config, undefined, mine)); },
    tokenChanged: (config, token) => { const mine = epoch; return serial(() => register(config, token, mine)); },
    unregister: (config) => {
      epoch += 1;
      return serial(async () => {
        // Written first: the caller may stop waiting while the request is still out, and the pairing goes either way.
        try { await ports.pendingRemoval.save({ config, at: now() }); } catch { /* nothing to do */ }
        try {
          await ports.remove(config);
          await ports.pendingRemoval.save(null);
        } catch (error) {
          if (credentialGone(error)) { try { await ports.pendingRemoval.save(null); } catch { /* nothing to do */ } }
        }
        try { await ports.sentDigest.save(null); } catch { /* nothing to do */ }
      });
    },
  };
}
