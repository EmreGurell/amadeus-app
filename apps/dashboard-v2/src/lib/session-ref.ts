import type { ChatSession } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";

// A chat lives where it was started: on this Mac or on a saved server. The UI
// keys everything by a numeric session id (route, runtime, drafts, storage), and
// two servers hand out the same small numbers, so a server's chat gets a
// shell id that says which server it is: slot * 2^32 + the server's own id.
// Local chats keep their plain id (slot 0). The api layer undoes this for every
// `/chat/sessions/<id>` path, so only the places that LIST or CREATE sessions,
// and the gateway calls, need to know about it.
const SLOT_SPAN = 2 ** 32;
const SLOTS_KEY = "amadeus.v2.serverSlots";

let slots: Record<string, number> | null = null;

function loadSlots(): Record<string, number> {
  if (slots) return slots;
  try {
    const parsed: unknown = JSON.parse(window.localStorage.getItem(SLOTS_KEY) ?? "{}");
    const valid: Record<string, number> = {};
    if (parsed && typeof parsed === "object") {
      for (const [id, slot] of Object.entries(parsed)) {
        if (typeof slot === "number" && Number.isInteger(slot) && slot >= 1 && slot < 2 ** 20) valid[id] = slot;
      }
    }
    slots = valid;
  } catch {
    slots = {};
  }
  return slots;
}

// A server keeps its slot for as long as the browser storage lives; slots are
// never reused, so a removed server's old ids cannot point at a new one.
export function slotForServer(serverId: string): number {
  const known = loadSlots();
  const existing = known[serverId];
  if (existing) return existing;
  const next = Math.max(0, ...Object.values(known)) + 1;
  known[serverId] = next;
  try { window.localStorage.setItem(SLOTS_KEY, JSON.stringify(known)); } catch { /* the slot then lasts for this page only */ }
  return next;
}

export function encodeSessionId(target: string, remoteId: number): number {
  if (target === LOCAL_ENV) return remoteId;
  return slotForServer(target) * SLOT_SPAN + remoteId;
}

export interface SessionRef { target: string; id: number }

export function decodeSessionId(id: number): SessionRef {
  if (!Number.isSafeInteger(id) || id < SLOT_SPAN) return { target: LOCAL_ENV, id };
  const slot = Math.floor(id / SLOT_SPAN);
  const target = Object.entries(loadSlots()).find(([, value]) => value === slot)?.[0];
  // An id whose server is gone has no valid target; Rust refuses it by name.
  return { target: target ?? `slot${slot}`, id: id % SLOT_SPAN };
}

export function targetOfSessionId(id: number): string { return decodeSessionId(id).target; }

// The arguments after a call's body that carry a server `target` (timeout,
// idempotency key, target); nothing at all for this Mac, so local calls stay as they were.
export function targetTail(env: string | null | undefined): [timeoutMs?: number, idempotencyKey?: string, target?: string] {
  const target = apiTargetOf(env);
  return target ? [undefined, undefined, target] : [];
}
// The same for a call that has no body argument.
export function bodylessTargetTail(env: string | null | undefined): [body?: unknown, timeoutMs?: number, idempotencyKey?: string, target?: string] {
  const target = apiTargetOf(env);
  return target ? [undefined, undefined, undefined, target] : [];
}

// What api calls take as `target`: nothing for this Mac, the server id otherwise.
export function apiTargetOf(env: string | null | undefined): string | undefined {
  return env && env !== LOCAL_ENV ? env : undefined;
}

const SESSION_PATH = /^(\/chat\/sessions\/)(\d+)(?=\/|\?|$)/;

// `/chat/sessions/<shell id>/...` -> the target and the path the server knows.
export function resolveSessionPath(path: string): { target: string | undefined; path: string } {
  const match = SESSION_PATH.exec(path);
  if (!match) return { target: undefined, path };
  const ref = decodeSessionId(Number(match[2]));
  if (ref.target === LOCAL_ENV) return { target: undefined, path };
  return { target: ref.target, path: `${match[1]}${ref.id}${path.slice(match[0].length)}` };
}

// Test hook: forget the cached slots so the next read comes from storage.
export function resetSessionSlotsForTests(): void { slots = null; }

// A chat row as another server reported it, rewritten into this app's id space.
// That server's projects are not this Mac's, so a server chat belongs to none.
export function shellSession(target: string, row: ChatSession): ChatSession {
  if (target === LOCAL_ENV) return row;
  return {
    ...row,
    id: encodeSessionId(target, row.id),
    parent_session_id: row.parent_session_id === null ? null : encodeSessionId(target, row.parent_session_id),
    project_id: null,
    chat_project_id: null,
  };
}
