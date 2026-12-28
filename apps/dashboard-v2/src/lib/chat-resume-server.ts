// Automatic resume owned by a server's gateway (VPS-2a). A gateway started with -chat-auto-resume says so in its
// /v1/meta ("chat.resume"): on such a server the gateway alone keeps the intent, sends the continue message when the
// limit resets (with nobody attached) and answers GET/PUT/DELETE /v1/chat/resumes. The app then only shows, turns on
// and off, and brings the resumed turn into the transcript. Everywhere else (this Mac's gateway, a server without the
// capability, a server whose meta cannot be read) the app's own intent and clock (usage-limit-resume.ts) run as before.

import { ApiError, apiJson } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import { parseGatewayMeta } from "@/lib/gateway-compat";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { readTurnCheckpoint } from "@/lib/chat-turn-checkpoint";
import { targetOfSessionId } from "@/lib/session-ref";
import { forgetResumesWhere } from "@/lib/usage-limit-resume";
import { GATEWAY_TURN_ID, parseServerResume, SERVER_RESUME_CAPABILITY, turnIdOfItemId, type ServerResume, type ServerResumeAnswer } from "@amadeus/chat-core/server-resume";
import { t } from "@amadeus/chat-core/i18n";

// The pure part (the intent's shape, the code texts, the card model, the reading schedule, the card's reader) lives
// in chat-core, shared with the mobile app; it is re-exported here unchanged.
export {
  AFTER_FIRE_POLL_MS, AFTER_FIRE_POLLS, ARMED_MAX_WAIT_MS, createServerResumePoller, ERROR_POLL_MS, FIRE_SETTLE_MS,
  MISSING_POLL_MS, nextServerResumePoll, parseServerResume, RESUME_CLIENT_MESSAGE_ID, SERVER_RESUME_CAPABILITY,
  SERVER_RESUME_COMPOSER_HINT, SERVER_RESUME_NOT_KEPT, SERVER_RESUME_REASON_TEXT, SERVER_RESUME_REFUSAL_TEXT,
  SERVER_RESUME_UNATTENDED_WARNING, SERVER_RESUME_UNREACHABLE, serverResumeCardModel, serverResumeReasonText,
  serverResumeRefusalText, type PollCounters, type ServerResume, type ServerResumeAnswer, type ServerResumeCardModel,
  type ServerResumePoller, type ServerResumeStatus, type ServerResumeView,
} from "@amadeus/chat-core/server-resume";

/** A journal that takes writes (a read-only one, newer schema, is not announced). */
export const SERVER_JOURNAL_CAPABILITY = "chat.journal";

// ---------------------------------------------------------------------------------------------------------
// The capability, per target.

/** A known answer is asked again after this long (a server may be updated or restarted with the switch). */
const CAPABILITY_TTL_MS = 5 * 60_000;
/** An unreadable meta is tried again after this long. */
const CAPABILITY_RETRY_MS = 30_000;
const META_TIMEOUT_MS = 8_000;

/** journal: the same meta also announced a journal that takes writes (chat.journal), read with it, no request more. */
interface CapabilityEntry { owns: boolean; journal?: boolean; checkedAt: number; failed: boolean; pending?: Promise<boolean> }
const capabilities = new Map<string, CapabilityEntry>();
const capabilityListeners = new Set<() => void>();
let capabilityVersion = 0;

function isServer(target: string | null | undefined): target is string {
  return typeof target === "string" && target !== "" && target !== LOCAL_ENV;
}

function capabilityChanged(): void {
  capabilityVersion += 1;
  for (const listener of [...capabilityListeners]) listener();
}

export function subscribeServerResumeCapability(listener: () => void): () => void {
  capabilityListeners.add(listener);
  return () => { capabilityListeners.delete(listener); };
}
export const getServerResumeCapabilityVersion = () => capabilityVersion;

/** What is known now, without asking: true only for a server whose gateway said it owns the resume. This Mac's
 *  gateway never does here, whatever its meta says (a second line of defence: its routes are never called). */
export function serverOwnsResume(target: string | null | undefined): boolean {
  return isServer(target) && capabilities.get(target)?.owns === true;
}

/** Whether target's gateway announced, in the meta read for chat.resume, a journal that takes writes (chat.journal):
 *  only then is its resume turn in a journal the app can read back (VPS-2b). Unknown counts as no. */
export function serverHasJournal(target: string | null | undefined): boolean {
  return isServer(target) && capabilities.get(target)?.journal === true;
}

/** Whether the answer for target is known (true or false); a server not asked yet, or being asked, is not. */
export function serverResumeKnown(target: string | null | undefined): boolean {
  if (!isServer(target)) return true;
  const entry = capabilities.get(target);
  return entry !== undefined && entry.checkedAt > 0;
}

/** A meta answer that does not hold up (200, but not a gateway meta): a failed read, never a "no". */
class UnreadableMeta extends Error {}

/** Reads target's /v1/meta once in a while. Only a valid meta changes what is known. An unreadable one (no answer, a
 *  timeout, an error, a 200 that is not a meta) counts as "no" while nothing better is known (a server without the
 *  capability must keep working as today); once a server said yes, it keeps that (a short network loss or a broken
 *  answer must not hand the intent back to the app's clock, which could send a second time). When a server says yes,
 *  the app's own intents for its chats are dropped unsent. */
export function ensureServerOwnsResume(target: string | null | undefined, now = Date.now()): Promise<boolean> {
  if (!isServer(target)) return Promise.resolve(false);
  const entry = capabilities.get(target);
  if (entry?.pending) return entry.pending;
  if (entry && entry.checkedAt > 0 && now - entry.checkedAt < (entry.failed ? CAPABILITY_RETRY_MS : CAPABILITY_TTL_MS)) {
    return Promise.resolve(entry.owns);
  }
  const pending = (async () => {
    let owns = false, failed = false, journal = false;
    try {
      const meta = parseGatewayMeta(await apiJson<unknown>("gateway", "GET", "/v1/meta", undefined, META_TIMEOUT_MS, undefined, target));
      if (!meta) throw new UnreadableMeta();
      owns = meta.capabilities.includes(SERVER_RESUME_CAPABILITY);
      journal = meta.capabilities.includes(SERVER_JOURNAL_CAPABILITY);
    } catch (error) {
      failed = true;
      owns = capabilities.get(target)?.owns === true;
      journal = capabilities.get(target)?.journal === true;
      // A 4xx is an old gateway without /v1/meta: a plain "no", not worth a warning.
      if (!(error instanceof ApiError && error.status >= 400 && error.status < 500)) {
        console.warn("Sunucunun otomatik devam yeteneği okunamadı:", error instanceof UnreadableMeta ? t("geçersiz yanıt")
          : error instanceof ApiError ? error.status : t("ağ"));
      }
    }
    const before = capabilities.get(target)?.owns;
    capabilities.set(target, { owns, journal, failed, checkedAt: Date.now() });
    if (owns) forgetServerOwnedLocalResumes(target);
    if (before !== owns || !entry || entry.checkedAt === 0) capabilityChanged();
    return owns;
  })();
  capabilities.set(target, { owns: entry?.owns ?? false, journal: entry?.journal, failed: entry?.failed ?? false,
    checkedAt: entry?.checkedAt ?? 0, pending });
  return pending;
}

/** The app's own intents for a server's chats, dropped without sending: the server's gateway owns them now (an
 *  intent left from before the update, or made while the meta was not known yet). */
export function forgetServerOwnedLocalResumes(target: string): void {
  forgetResumesWhere((intent) => {
    const match = /^session:(\d+)$/.exec(intent.chatKey);
    return match !== null && targetOfSessionId(Number(match[1])) === target;
  });
}

// Limits seen while their server owned the resume. If that server later says "no" (the switch was turned off), its
// gateway may still hold an armed intent for them: the app's own card must not start a second one by itself. Only new
// limits get today's behaviour.
const serverOwnedLimits = new Set<string>();
export function rememberServerOwnedLimit(limitId: string): void { serverOwnedLimits.add(limitId); }
export function limitWasServerOwned(limitId: string): boolean { return serverOwnedLimits.has(limitId); }

export function resetServerResumeCapabilityForTests(): void {
  capabilities.clear();
  serverOwnedLimits.clear();
  capabilityChanged();
}

// ---------------------------------------------------------------------------------------------------------
// The gateway's intents (GET /v1/chat/resumes).

const str = (value: unknown): value is string => typeof value === "string" && value !== "";

export async function listServerResumes(target: string): Promise<ServerResume[]> {
  if (!isServer(target)) throw new Error(t("Bu bilgisayarın gateway'inde sunucu devamı yok"));
  const raw = await apiJson<unknown>("gateway", "GET", "/v1/chat/resumes", undefined, undefined, undefined, target);
  return Array.isArray(raw) ? raw.flatMap((entry) => { const parsed = parseServerResume(entry); return parsed ? [parsed] : []; }) : [];
}


function refusalOf(error: unknown): ServerResumeAnswer {
  if (!(error instanceof ApiError) || error.status === 0) return { ok: false, status: 0, code: "unreachable" };
  try {
    const body = JSON.parse(error.body) as { code?: unknown; resume?: unknown };
    const resume = parseServerResume(body.resume);
    return { ok: false, status: error.status, code: str(body.code) ? body.code : "unknown", ...(resume ? { resume } : {}) };
  } catch {
    return { ok: false, status: error.status, code: "unknown" };
  }
}

async function change(target: string, method: "PUT" | "DELETE", limitTurnId: string, body?: unknown): Promise<ServerResumeAnswer> {
  if (!isServer(target)) return { ok: false, status: 0, code: "local" };
  try {
    const raw = await apiJson<unknown>("gateway", method, `/v1/chat/resumes/${encodeURIComponent(limitTurnId)}`, body,
      undefined, undefined, target);
    const resume = parseServerResume(raw);
    return resume ? { ok: true, resume } : { ok: false, status: 200, code: "unknown" };
  } catch (error) {
    return refusalOf(error);
  }
}

export function updateServerResume(target: string, limitTurnId: string,
  body: { enabled: boolean; unattended?: boolean; revision: number }): Promise<ServerResumeAnswer> {
  return change(target, "PUT", limitTurnId, body);
}

export function cancelServerResume(target: string, limitTurnId: string): Promise<ServerResumeAnswer> {
  return change(target, "DELETE", limitTurnId);
}

// ---------------------------------------------------------------------------------------------------------
// Which intent a limit card shows: the limit error's turn id (its item id is turn:<turn id>:<seq>, the id the
// gateway gave the turn), else the checkpoint its opening message carries. Neither: no intent is guessed.

export function limitTurnIdOf(limit: { item: { id: string }; user?: { input?: unknown } }): string | null {
  const fromItem = turnIdOfItemId(limit.item.id);
  if (fromItem) return fromItem;
  const fromOpener = readTurnCheckpoint(limit.user?.input)?.id;
  return fromOpener && GATEWAY_TURN_ID.test(fromOpener) ? fromOpener : null;
}

// ---------------------------------------------------------------------------------------------------------
// A chat being deleted (or archived): its open intents on the server are cancelled first. Best effort: a failure
// never stops the delete, but it is logged. The delete never waits on the capability: only a server already known
// to own the resume is asked (the sidebar reads the capability in the background as it lists a server's chats), and
// the cancel itself gets at most DELETE_CANCEL_TIMEOUT_MS. Anywhere else nothing is asked and nothing waits.

export const DELETE_CANCEL_TIMEOUT_MS = 3_000;

export async function cancelServerResumesForChat(sessionId: number, deps: {
  owns?: (target: string) => boolean;
  list?: (target: string) => Promise<ServerResume[]>;
  cancel?: (target: string, limitTurnId: string) => Promise<ServerResumeAnswer>;
  warn?: (message: string, detail?: unknown) => void;
  timeoutMs?: number;
} = {}): Promise<void> {
  const target = targetOfSessionId(sessionId);
  if (!isServer(target) || !(deps.owns ?? serverOwnsResume)(target)) return;
  const warn = deps.warn ?? ((message, detail) => console.warn(message, detail));
  const work = (async () => {
    try {
      const conversation = journalConversationId(sessionId);
      const open = (await (deps.list ?? listServerResumes)(target))
        .filter((resume) => resume.conversationId === conversation && (resume.status === "armed" || resume.status === "blocked"));
      for (const resume of open) {
        const answer = await (deps.cancel ?? cancelServerResume)(target, resume.limitTurnId);
        if (!answer.ok && answer.status !== 404) warn(t("Silinen sohbetin otomatik devamı sunucuda iptal edilemedi:"), answer.code);
      }
    } catch (error) {
      warn(t("Silinen sohbetin otomatik devamı sunucuda iptal edilemedi:"), error instanceof ApiError ? error.status : t("ağ"));
    }
  })();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<"late">((resolve) => { timer = setTimeout(() => resolve("late"), deps.timeoutMs ?? DELETE_CANCEL_TIMEOUT_MS); });
  const outcome = await Promise.race([work.then(() => "done" as const), late]);
  clearTimeout(timer);
  if (outcome === "late") warn(t("Silinen sohbetin otomatik devamı sunucuda zamanında iptal edilemedi:"), t("süre doldu"));
}
