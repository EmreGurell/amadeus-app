import { t } from "./i18n.ts";
// Automatic resume owned by a server's gateway (VPS-1b/2a): the pure part both clients share. A gateway started with
// -chat-auto-resume says so in its /v1/meta ("chat.resume"); it alone keeps the intent, sends the continue message when
// the limit resets (with nobody attached) and answers GET/PUT/DELETE /v1/chat/resumes. A client only shows, turns on
// and off, and brings the resumed turn into the transcript. What is here has no I/O and no platform: the intent's
// shape, the plain Turkish for every code, what a card shows, when to read again, and the card's reader (its list
// function is the caller's). The desktop (apps/dashboard-v2/src/lib/chat-resume-server.ts) re-exports it unchanged.

export const SERVER_RESUME_CAPABILITY = "chat.resume";

/** The gateway's continue message (internal/httpapi/chat_resume.go chatResumePrompt); the desktop's CONTINUE_PROMPT
 *  is the same text (both are checked against the Go source in the tests). */
export const SERVER_RESUME_PROMPT = "Kullanım limiti nedeniyle yarıda kaldı. Kaldığın yerden devam et; tamamlanmış adımları yeniden yapma.";

// ---------------------------------------------------------------------------------------------------------
// The gateway's intents (GET /v1/chat/resumes).

export type ServerResumeStatus = "armed" | "firing" | "fired" | "failed" | "cancelled" | "stale" | "blocked";
const STATUSES: readonly ServerResumeStatus[] = ["armed", "firing", "fired", "failed", "cancelled", "stale", "blocked"];

export interface ServerResume {
  chatId: string;
  conversationId?: string;
  limitTurnId: string;
  status: ServerResumeStatus;
  reason?: string;
  fireAt: number;
  retryAt: number;
  retrySource: string;
  brand?: string;
  account?: string;
  unattended: boolean;
  /** The resumed turn would ask before running tools (its approval mode is ask). */
  asksApproval: boolean;
  firedTurnId?: string;
  clientMessageId: string;
  revision: number;
  changedAt: number;
}

const str = (value: unknown): value is string => typeof value === "string" && value !== "";
const time = (value: unknown): number => (typeof value === "string" ? Date.parse(value) : NaN);

export function parseServerResume(raw: unknown): ServerResume | null {
  if (typeof raw !== "object" || raw === null) return null;
  const r = raw as Record<string, unknown>;
  const fireAt = time(r.fire_at), retryAt = time(r.retry_at), changedAt = time(r.changed_at);
  if (!str(r.chat_id) || !str(r.limit_turn_id) || !STATUSES.includes(r.status as ServerResumeStatus)
    || !Number.isFinite(fireAt) || typeof r.revision !== "number" || !Number.isSafeInteger(r.revision)) return null;
  return {
    chatId: r.chat_id, limitTurnId: r.limit_turn_id, status: r.status as ServerResumeStatus,
    fireAt, retryAt: Number.isFinite(retryAt) ? retryAt : fireAt, retrySource: typeof r.retry_source === "string" ? r.retry_source : "",
    unattended: r.unattended === true, asksApproval: r.asks_approval !== false,
    clientMessageId: typeof r.client_message_id === "string" ? r.client_message_id : "", revision: r.revision,
    changedAt: Number.isFinite(changedAt) ? changedAt : 0,
    ...(str(r.conversation_id) ? { conversationId: r.conversation_id } : {}),
    ...(str(r.reason) ? { reason: r.reason } : {}),
    ...(str(r.brand) ? { brand: r.brand } : {}),
    ...(str(r.account) ? { account: r.account } : {}),
    ...(str(r.fired_turn_id) ? { firedTurnId: r.fired_turn_id } : {}),
  };
}

/** A change's answer: the intent as it is now, or the refusal's code (with the intent when the gateway sent it).
 *  status 0: the server could not be reached. */
export type ServerResumeAnswer = { ok: true; resume: ServerResume } | { ok: false; status: number; code: string; resume?: ServerResume };

// ---------------------------------------------------------------------------------------------------------
// Plain Turkish for every code the gateway can write or answer. A code is never shown as it is.

export const SERVER_RESUME_REASON_TEXT: Readonly<Record<string, string>> = {
  // The scheduler's own.
  interrupted: t("sunucu gönderim sırasında yeniden başladı; mesajın gidip gitmediği bilinmiyor"),
  account_failed: t("aynı hesaptaki önceki otomatik devam başlatılamadı"),
  fire_panic: t("sunucuda beklenmeyen bir hata oldu"),
  not_started: t("devam turu başlatılamadı"),
  late: t("sunucu sıfırlanma saatini bir saatten fazla kaçırdı"),
  superseded: t("aynı sohbette daha yeni bir limit var"),
  new_turn_started: t("sohbete yeni mesaj yazıldı"),
  not_requested: t("otomatik devam bu mesaj için açık değildi"),
  resume_hit_limit: t("devam da limite takıldı"),
  cancelled: t("otomatik devamı kapattın"),
  // Checks right before the send.
  recipe_unreadable: t("sunucudaki devam kaydı okunamadı"),
  chat_not_found: t("sohbet sunucuda bulunamadı"),
  chat_busy: t("sohbette süren bir tur vardı"),
  target_changed: t("sohbetin ajanı ya da modeli değişti"),
  folder_changed: t("sohbetin klasörü değişti"),
  folder_missing: t("sohbetin klasörü sunucuda bulunamadı"),
  history_unsaved: t("sohbet geçmişi sunucuda kaydedilmemiş"),
  account_changed: t("sohbetin hesabı değişti"),
  no_account: t("uygun hesap kalmadı"),
  project_not_found: t("sohbetin projesi bulunamadı"),
  project_unavailable: t("proje talimatları okunamadı"),
  chat_conflict: t("sohbet başka bir yerde kullanılıyordu"),
  invalid_request: t("devam mesajı sunucuda reddedildi"),
  not_found: t("sohbet ya da ajan bulunamadı"),
  upstream_unavailable: t("sağlayıcıya ulaşılamadı"),
  unavailable: t("sunucu o an hazır değildi"),
  start_failed: t("devam turu başlatılamadı"),
  unattended_required: t("sohbet onaysız modda ve kimse yokken devam izni verilmemiş"),
  approval_mode_unreadable: t("sohbetin izin modu okunamadı"),
  // Why a limit was not kept (422).
  reset_time_untrusted: t("sıfırlanma saati kesin değil"),
  reset_too_soon: t("sıfırlanma saati çok yakın ya da geçmiş"),
  reset_too_far: t("sıfırlanma saati çok uzak"),
  no_session: t("sohbetin sağlayıcı oturumu yok"),
  recipe_too_large: t("devam kaydı çok büyük"),
  record_unreadable: t("sohbet kaydı okunamadı"),
  not_recorded: t("devam kaydı tutulamadı"),
};

const GENERIC_REASON = t("bilinmeyen bir neden");
const has = (table: Readonly<Record<string, string>>, key: string) => Object.prototype.hasOwnProperty.call(table, key);

export function serverResumeReasonText(code: string | undefined): string {
  return (code && has(SERVER_RESUME_REASON_TEXT, code) ? SERVER_RESUME_REASON_TEXT[code] : undefined) ?? GENERIC_REASON;
}

// A change the gateway refused (PUT / DELETE), as a short line on the card.
export const SERVER_RESUME_REFUSAL_TEXT: Readonly<Record<string, string>> = {
  resume_firing: t("Devam mesajı şu an gönderiliyor"),
  resume_final: t("Bu otomatik devam tamamlandı ya da kapandı"),
  resume_obsolete: t("Sohbete bu limitten sonra yeni mesaj yazıldı; bu otomatik devam açılamaz"),
  reset_too_soon: t("Sıfırlanma saati çok yakın ya da geçmiş; elle yeniden dene"),
  reset_too_far: t("Sıfırlanma saati çok uzak; elle yeniden dene"),
  unattended_required: t("Bu sohbet onaysız modda; önce kimse yokken devam izni ver"),
  owner_only: t("Bu izni yalnız sunucunun sahibi verebilir"),
  resume_not_found: t("Sunucuda bu limit için otomatik devam kaydı yok"),
  resume_unavailable: t("Sunucuda otomatik devam şu an kullanılamıyor"),
  unreachable: t("Sunucuya ulaşılamadı"),
};

export function serverResumeRefusalText(code: string): string {
  if (has(SERVER_RESUME_REFUSAL_TEXT, code)) return SERVER_RESUME_REFUSAL_TEXT[code]!;
  if (has(SERVER_RESUME_REASON_TEXT, code)) {
    const reason = SERVER_RESUME_REASON_TEXT[code]!;
    return t("Otomatik devam kurulamadı: {reason}", { reason });
  }
  return t("Otomatik devam değiştirilemedi");
}

// ---------------------------------------------------------------------------------------------------------
// Turn ids. The gateway names a turn turn-ap-<hex16|digits>; a live item of a turn is keyed turn:<turn id>:<seq>, and
// a saved turn checkpoint sits on an item's input as _amadeusTurn.id. A limit card finds its intent by the limit
// turn's id; neither form found means no intent is guessed.

export const GATEWAY_TURN_ID = /^turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})$/;
const TURN_ITEM = /^turn:(turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})):\d+$/;

/** The fixed id of the gateway's resume message for a limit turn (chatresume.ClientMessageIDFor). */
export const RESUME_CLIENT_MESSAGE_ID = /^resume:turn-ap-(?:[0-9a-f]{16}|[0-9]{1,20})$/;

/** The id a live item of a gateway turn gets (the desktop's openTurnStream does the same). */
export function turnItemId(turnId: string, seq: number): string {
  return `turn:${turnId}:${seq}`;
}

/** The gateway turn id an item id names (turn:<turn id>:<seq>), or null. */
export function turnIdOfItemId(id: string | null | undefined): string | null {
  return (id && TURN_ITEM.exec(id)?.[1]) || null;
}

/** The turn id of a saved checkpoint on an item's input (_amadeusTurn.id), when it is a gateway turn id. */
export function checkpointTurnIdOf(input: unknown): string | null {
  const id = (input as { _amadeusTurn?: { id?: unknown } } | null | undefined)?._amadeusTurn?.id;
  return typeof id === "string" && GATEWAY_TURN_ID.test(id) ? id : null;
}

/** Whether saved or shown items hold a turn: one of its live items, or its checkpoint. */
export function itemsHoldTurn(items: readonly { id?: string | null; input?: unknown }[], turnId: string): boolean {
  return GATEWAY_TURN_ID.test(turnId)
    && items.some((item) => turnIdOfItemId(item.id) === turnId || checkpointTurnIdOf(item.input) === turnId);
}

/** The opening message of a gateway resume turn as a client writes it: the continue message, marked like a resume
 *  the person sent ("Otomatik devam", input.auto_resume "continue"), under the id the gateway gave it. Null for an id
 *  that is not resume:<turn id>. */
export function serverResumeOpenerItem(clientMessageId: string): { id: string; kind: "user"; text: string; input: { auto_resume: "continue" } } | null {
  if (!RESUME_CLIENT_MESSAGE_ID.test(clientMessageId)) return null;
  return { id: clientMessageId, kind: "user", text: SERVER_RESUME_PROMPT, input: { auto_resume: "continue" } };
}

// ---------------------------------------------------------------------------------------------------------
// What the card shows, from what is known. Pure, so every state is testable without the UI.

export interface ServerResumeView {
  /** At least one answer came from the server (or a failure before any). */
  loaded: boolean;
  /** The intent of this limit, as last read. */
  resume: ServerResume | null;
  /** This limit is the turn an earlier intent sent: the resume itself hit the limit. */
  followUpOf?: ServerResume;
  /** The last read failed: what is shown is the last known state. */
  unreachable: boolean;
  /** The last change was refused, in plain words. */
  refusal?: string;
  /** A change is on its way. */
  busy: boolean;
  /** The resumed turn waits on an approval (from the turn listing). */
  awaitingApproval: boolean;
}

export interface ServerResumeCardModel {
  note: string | null;
  warning: string | null;
  /** The main switch; absent when there is nothing to switch. */
  auto?: { enabled: boolean; disabled: boolean };
  /** The unattended permission (an approval-free chat); absent when not relevant. */
  permission?: { granted: boolean; disabled: boolean };
  /** A resume the server did not send in time: offer "Şimdi devam et". */
  resumeNow: boolean;
}

export const SERVER_RESUME_UNATTENDED_WARNING = t("Bu sohbet onaysız modda; kimse yokken devam etmesi için bu sohbete ayrıca izin ver. ")
  + t("İzin verirsen devam turu araçları sormadan çalıştırır.");
export const SERVER_RESUME_COMPOSER_HINT = t("Mesaj gönderirsen ya da anahtarı kapatırsan iptal olur");
export const SERVER_RESUME_NOT_KEPT = t("Sıfırlanma saati kesin değil; sunucu otomatik devam kurmadı, elle yeniden dene");
export const SERVER_RESUME_UNREACHABLE = t("Sunucuya ulaşılamadı");

function armedNote(at: number, now: number, format: { clock: (date: Date) => string; countdown: (ms: number) => string }): string {
  const left = at - now;
  return t("{format}'de sunucu otomatik devam ettirecek{part}", { format: format.clock(new Date(at)), part: left > 0 ? t(" · {format} kaldı", { format: format.countdown(left) }) : "" })
    + t(" · Uygulama kapalı olsa da sunucu devam ettirir");
}


export function serverResumeCardModel(view: ServerResumeView, now: number, format: {
  clock: (date: Date) => string; countdown: (ms: number) => string;
}, opts: { followUp: boolean }): ServerResumeCardModel {
  const pieces: string[] = [];
  let warning: string | null = null;
  let auto: ServerResumeCardModel["auto"];
  let permission: ServerResumeCardModel["permission"];
  let resumeNow = false;
  const locked = view.busy || view.unreachable;
  const resume = view.resume;
  if (!view.loaded) {
    pieces.push(t("Sunucudaki otomatik devam durumu okunuyor"));
  } else if (view.followUpOf || (!resume && opts.followUp)) {
    pieces.push(t("Otomatik devam yine limite takıldı; bu kartta otomatik devam kapalı geldi"));
  } else if (!resume) {
    pieces.push(view.unreachable ? SERVER_RESUME_UNREACHABLE : SERVER_RESUME_NOT_KEPT);
  } else {
    switch (resume.status) {
      case "armed":
        pieces.push(armedNote(resume.fireAt, now, format));
        pieces.push(SERVER_RESUME_COMPOSER_HINT);
        auto = { enabled: true, disabled: locked };
        if (!resume.asksApproval) {
          warning = SERVER_RESUME_UNATTENDED_WARNING;
          permission = { granted: resume.unattended, disabled: locked };
          if (!resume.unattended) pieces.push(t("İzin vermezsen saat gelince gönderilmez"));
        }
        break;
      case "blocked":
        if (resume.asksApproval) {
          pieces.push(t("Otomatik devam bekliyor; anahtarı açarsan sunucu devam ettirir"));
          auto = { enabled: false, disabled: locked };
        } else {
          pieces.push(t("Saat geldi ama gönderilmedi: kimse yokken devam izni yok"));
          warning = SERVER_RESUME_UNATTENDED_WARNING;
          permission = { granted: false, disabled: locked };
        }
        break;
      case "firing":
        pieces.push(t("Sunucu devam mesajını şu an gönderiyor"));
        break;
      case "fired":
        pieces.push(resume.reason === "resume_hit_limit" ? t("Sunucu devam ettirdi; devam da limite takıldı")
          : view.awaitingApproval ? t("Sunucu devam ettirdi; devam turu onay bekliyor") : t("Sunucu otomatik devam ettirdi"));
        break;
      case "failed":
        pieces.push(t("Otomatik devam gönderilemedi: {reason}", { reason: serverResumeReasonText(resume.reason) }));
        break;
      case "stale":
        pieces.push(t("Limit sıfırlandı ama sunucu zamanında devam ettiremedi. Şimdi devam et?"));
        resumeNow = true;
        break;
      case "cancelled":
        if (resume.reason === "new_turn_started" || resume.reason === "superseded") {
          pieces.push(t("Otomatik devam kapandı: {reason}", { reason: serverResumeReasonText(resume.reason) }));
        } else {
          pieces.push(resume.reason === "cancelled" ? t("Otomatik devam kapalı") : t("Otomatik devam kapalı; açarsan sunucu saat gelince devam ettirir"));
          auto = { enabled: false, disabled: locked || resume.fireAt <= now };
        }
        break;
    }
    if (view.unreachable) pieces.push(SERVER_RESUME_UNREACHABLE);
  }
  if (view.refusal) pieces.push(view.refusal);
  return { note: pieces.length ? pieces.join(" · ") : null, warning, ...(auto ? { auto } : {}),
    ...(permission ? { permission } : {}), resumeNow };
}

// ---------------------------------------------------------------------------------------------------------
// When to read again. Pure: the next delay from what is known, or null to wait for the next focus or event.

/** Right after a limit the gateway may not have written its intent yet: a few quick reads. */
export const MISSING_POLL_MS = [1_500, 4_000, 10_000] as const;
/** The server did not answer: a few reads with a growing pause. */
export const ERROR_POLL_MS = [5_000, 15_000, 60_000] as const;
/** An armed intent far off is read at least this often (another device may change it). */
export const ARMED_MAX_WAIT_MS = 10 * 60_000;
/** Read this long after the fire time first, then every AFTER_FIRE_POLL_MS... */
export const FIRE_SETTLE_MS = 2_000;
export const AFTER_FIRE_POLL_MS = 4_000;
/** ...at most this many times (about two minutes), until the result is there. A "firing" answer has its own count
 *  of the same size, kept whatever its fire time says (a fire time in the future must not keep it reading). */
export const AFTER_FIRE_POLLS = 30;

export interface PollCounters { missing: number; errors: number; afterFire: number; firing: number }

export function nextServerResumePoll(view: Pick<ServerResumeView, "loaded" | "resume" | "unreachable" | "followUpOf">,
  counters: PollCounters, now: number, live: boolean): number | null {
  if (view.unreachable) return ERROR_POLL_MS[counters.errors] ?? null;
  if (!view.loaded || view.followUpOf) return null;
  const resume = view.resume;
  if (!resume) return live ? MISSING_POLL_MS[counters.missing] ?? null : null;
  if (resume.status === "firing") return counters.firing < AFTER_FIRE_POLLS ? AFTER_FIRE_POLL_MS : null;
  if (resume.status === "armed" && now < resume.fireAt) {
    return Math.max(1_000, Math.min(ARMED_MAX_WAIT_MS, resume.fireAt - now + FIRE_SETTLE_MS));
  }
  if (resume.status === "armed") return counters.afterFire < AFTER_FIRE_POLLS ? AFTER_FIRE_POLL_MS : null;
  return null;
}

// ---------------------------------------------------------------------------------------------------------
// The card's reader: reads the list, keeps the last known state, reads again on its schedule; stop() leaves no
// timer behind.

export interface ServerResumePoller {
  start(): void;
  /** Read now (opened, a limit event, a change refused); the bounded counters start over. */
  refresh(): void;
  /** The window got focus: like refresh, but a read already on its way is the answer (no second request). */
  focus(): void;
  /** An answer to a change: shown at once. */
  apply(resume: ServerResume): void;
  setBusy(busy: boolean, refusal?: string): void;
  setAwaitingApproval(waiting: boolean): void;
  view(): ServerResumeView;
  stop(): void;
}

export function createServerResumePoller(options: {
  limitTurnId: string | null;
  live: boolean;
  list: () => Promise<ServerResume[]>;
  onChange: (view: ServerResumeView) => void;
  now?: () => number;
}): ServerResumePoller {
  const now = options.now ?? Date.now;
  let state: ServerResumeView = { loaded: false, resume: null, unreachable: false, busy: false, awaitingApproval: false };
  const counters: PollCounters = { missing: 0, errors: 0, afterFire: 0, firing: 0 };
  let inFlight = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let stopped = false;
  let reading = 0;
  const resetCounters = () => { counters.missing = 0; counters.errors = 0; counters.afterFire = 0; counters.firing = 0; };
  const set = (next: Partial<ServerResumeView>) => { state = { ...state, ...next }; if (!stopped) options.onChange(state); };
  const clear = () => { if (timer !== undefined) clearTimeout(timer); timer = undefined; };
  const plan = () => {
    clear();
    if (stopped) return;
    const delay = nextServerResumePoll(state, counters, now(), options.live);
    if (delay === null) return;
    timer = setTimeout(() => {
      timer = undefined;
      if (state.unreachable) counters.errors += 1;
      else if (!state.resume) counters.missing += 1;
      else if (state.resume.status === "firing") counters.firing += 1;
      else if (now() >= state.resume.fireAt) counters.afterFire += 1;
      void read();
    }, delay);
  };
  const read = async () => {
    if (stopped) return;
    if (!options.limitTurnId) { set({ loaded: true, resume: null }); return; }
    const mine = ++reading;
    inFlight += 1;
    try {
      const all = await options.list().finally(() => { inFlight -= 1; });
      if (stopped || mine !== reading) return;
      const resume = all.find((entry) => entry.limitTurnId === options.limitTurnId) ?? null;
      const followUpOf = resume ? undefined : all.find((entry) => entry.firedTurnId === options.limitTurnId);
      set({ loaded: true, resume, followUpOf, unreachable: false });
    } catch {
      if (stopped || mine !== reading) return;
      set({ loaded: true, unreachable: true });
    }
    plan();
  };
  return {
    start: () => { void read(); },
    refresh: () => { resetCounters(); clear(); void read(); },
    focus: () => { resetCounters(); if (inFlight > 0) return; clear(); void read(); },
    apply: (resume) => { reading += 1; set({ resume, unreachable: false, loaded: true }); plan(); },
    setBusy: (busy, refusal) => set({ busy, refusal }),
    setAwaitingApproval: (waiting) => { if (state.awaitingApproval !== waiting) set({ awaitingApproval: waiting }); },
    view: () => state,
    stop: () => { stopped = true; clear(); },
  };
}
