import { apiJson } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { decodeSessionId } from "@/lib/session-ref";
import { journalConversationId } from "@/lib/chat-journal-ids";
import { USER_STOPPED_TEXT, accountlessNoticeText, contextBreakdownToWire, emptyTranscript, isMidTurnUser, parseContextBreakdown, sentFiles, toWire,
  transcriptReducer, type StreamEvent, type WireItem } from "@/lib/transcript";
import { limitFieldsFromSnake, limitFieldsToSnake } from "@amadeus/chat-core/usage-limit";
import { autoResumeKindOf, isWakeupTurn } from "@/lib/usage-limit";
import { t, tKey } from "@amadeus/chat-core/i18n";

// Defterden OKUMA, GÖLGE aşaması. Gateway'in sohbet defteri (chatjournal) satırlarını
// backend'in WireItem biçimine çevirir ve backend geçmişiyle karşılaştırır; ekrana
// hiçbir şey çizilmez. Amaç, defterin geçmişi birebir taşıdığını gerçek veride görmek.
// Hiçbir şeyi bloklamaz, hatalar yutulur, kullanıcı içeriği asla loglanmaz.

export const JOURNAL_SHADOW_READ_FLAG = "amadeus.journalShadowRead";

// Ayarlar > Genel bayrakları açıp kapatır (yayın sürümünde konsol yok). Varsayılan hep kapalı: anahtar yoksa kapalı.
const JOURNAL_FLAGS_EVENT = "amadeus:journal-flags";
const JOURNAL_STATS_EVENT = "amadeus:journal-stats";
const JOURNAL_STATS_KEY = "amadeus.journalStats";
const MAX_STAT_COUNT = 999_999;
// Sonuç adı yalnız küçük harf ve alt çizgi olabilir; içerik ya da kimlik bu yoldan sayaca giremez.
const STAT_NAME = /^[a-z_]{1,32}$/;

function notify(event: string): void {
  try { window.dispatchEvent(new Event(event)); } catch { /* pencere yok */ }
}

function subscribeTo(event: string, listener: () => void): () => void {
  window.addEventListener(event, listener);
  window.addEventListener("storage", listener);
  return () => { window.removeEventListener(event, listener); window.removeEventListener("storage", listener); };
}

export function writeJournalFlag(flag: string, enabled: boolean): void {
  try {
    if (enabled) localStorage.setItem(flag, "1");
    else localStorage.removeItem(flag);
  } catch { /* isteğe bağlı arayüz tercihi */ }
  notify(JOURNAL_FLAGS_EVENT);
}

export function subscribeJournalFlags(listener: () => void): () => void {
  return subscribeTo(JOURNAL_FLAGS_EVENT, listener);
}

// Yalnız sayılar ve sonuç adları: sohbet içeriği, kimlik ya da metin asla yazılmaz.
export interface JournalStats {
  read: Record<string, number>;
  shadow: Record<string, number>;
}

const EMPTY_STATS: JournalStats = { read: {}, shadow: {} };

function cleanCounts(value: unknown): Record<string, number> {
  const counts: Record<string, number> = {};
  if (typeof value !== "object" || value === null) return counts;
  for (const [name, count] of Object.entries(value)) {
    if (STAT_NAME.test(name) && typeof count === "number" && Number.isFinite(count) && count > 0) {
      counts[name] = Math.min(Math.floor(count), MAX_STAT_COUNT);
    }
  }
  return counts;
}

function parseStats(raw: string | null): JournalStats {
  if (!raw) return EMPTY_STATS;
  try {
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null) return EMPTY_STATS;
    const record = parsed as Record<string, unknown>;
    return { read: cleanCounts(record.read), shadow: cleanCounts(record.shadow) };
  } catch {
    return EMPTY_STATS; // bozuk JSON: boş sayaç
  }
}

// useSyncExternalStore için kararlı anlık görüntü: ham metin değişmedikçe aynı nesne döner.
let statsCache: { raw: string | null; value: JournalStats } = { raw: null, value: EMPTY_STATS };

export function readJournalStats(): JournalStats {
  let raw: string | null = null;
  try { raw = localStorage.getItem(JOURNAL_STATS_KEY); } catch { return EMPTY_STATS; }
  if (statsCache.raw !== raw) statsCache = { raw, value: parseStats(raw) };
  return statsCache.value;
}

export function recordJournalStat(source: "read" | "shadow", outcome: string): void {
  try {
    if (!STAT_NAME.test(outcome)) return;
    const stats = readJournalStats();
    const next: JournalStats = { read: { ...stats.read }, shadow: { ...stats.shadow } };
    next[source][outcome] = Math.min((next[source][outcome] ?? 0) + 1, MAX_STAT_COUNT);
    localStorage.setItem(JOURNAL_STATS_KEY, JSON.stringify(next));
    notify(JOURNAL_STATS_EVENT);
  } catch { /* sayaç isteğe bağlı; hata yutulur */ }
}

export function resetJournalStats(): void {
  try { localStorage.removeItem(JOURNAL_STATS_KEY); } catch { /* isteğe bağlı */ }
  notify(JOURNAL_STATS_EVENT);
}

export function subscribeJournalStats(listener: () => void): () => void {
  return subscribeTo(JOURNAL_STATS_EVENT, listener);
}
const PAGE_LIMIT = 500;
// Sayfa sayısı üst sınırı: sınırı aşan geçmiş yarım karşılaştırılmaz, okunamadı sayılır.
export const MAX_READ_PAGES = 40;
const LEGACY_ID_PREFIX = "legacy:";
// Gateway bir turu durdurunca akış bu iletiyle hata verir; kullanıcı için bu bir hata değil "Durduruldu"dur.
const TURN_ID_PREFIX = "turn:";
const CANCEL_MESSAGE = "context canceled";

// Defterin tutmadığı türler: onay kartı ve bekleme işareti canlı durumdur, geçmiş değil.
const NOT_JOURNALED = new Set(["approval", "waiting_account"]);

interface JournalRow {
  epoch?: unknown;
  seq?: unknown;
  kind?: unknown;
  item_id?: unknown;
  revision?: unknown;
  turn_id?: unknown;
  client_message_id?: unknown;
  data?: unknown;
}

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null;
const asString = (value: unknown): string | null => (typeof value === "string" ? value : null);
const asNumber = (value: unknown): number | null => (typeof value === "number" && Number.isFinite(value) ? value : null);

function wireItem(id: string | undefined, kind: string, fields: Partial<WireItem> = {}): WireItem {
  return { ...(id ? { id } : {}), kind, text: null, tool: null, input: null, output: null, is_error: null,
    cost_usd: null, input_tokens: null, output_tokens: null, ...fields };
}

// Bağlam doluluğu ve sıkıştırma sayıları backend'de öğenin `input` JSON'unda durur (chat-core toWire);
// defter satırından da aynı biçim üretilir ki iki kaynak aynı öğeyi versin. Eksik ya da bozuk sayı taşınmaz.
function doneInput(data: Record<string, unknown>): Record<string, unknown> | null {
  const tokens = asNumber(data.context_tokens);
  const window = asNumber(data.context_window);
  const breakdown = parseContextBreakdown(data.context_breakdown);
  const input: Record<string, unknown> = tokens !== null && window !== null && tokens > 0 && window > 0
    ? { context_tokens: tokens, context_window: window } : {};
  if (breakdown) input.context_breakdown = contextBreakdownToWire(breakdown);
  return Object.keys(input).length > 0 ? input : null;
}

function accountSwitchInput(raw: unknown): Record<string, unknown> | null {
  if (!isRecord(raw)) return null;
  const input: Record<string, unknown> = {};
  for (const key of ["from_account", "to_account", "error_class"]) {
    const value = asString(raw[key]);
    if (value) input[key] = value;
  }
  return input.from_account || input.to_account ? input : null;
}

// A notice to the person's `input` as chat-core toWire stores it: notice_id, and title and at when the row has them.
function noticeInput(noticeId: string, data: Record<string, unknown>): Record<string, unknown> {
  const input: Record<string, unknown> = { notice_id: noticeId };
  const title = asString(data.title);
  const at = asString(data.at);
  if (title) input.title = title;
  if (at) input.at = at;
  return input;
}

// Files handed to the person (H7.3c, SendFileToUser) are journaled as a notice line with their file_id: chat-core's
// user_file item, its fields in `input` and its files as attachments, as toWire stores them. Null for a line that has
// no file_id or no readable file: it stays the notice line it is.
function userFileItem(id: string | undefined, data: Record<string, unknown>): WireItem | null {
  const fileId = asString(data.file_id);
  const attachments = fileId ? sentFiles(data.files) : [];
  if (attachments.length === 0) return null;
  const input: Record<string, unknown> = { file_id: fileId };
  const caption = asString(data.caption);
  const at = asString(data.at);
  if (caption) input.caption = caption;
  if (at) input.at = at;
  return wireItem(id, "user_file", { input, attachments });
}

// A page shown to the person (H7.3d, Artifact) is journaled as a notice line with its artifact_id and the live event's
// own fields, the event's id as publish_id: chat-core makes of it the item it made of the event. Null for a line that
// has no artifact_id or does not name a version and its page: it stays the notice line it is.
function userArtifactItem(id: string | undefined, data: Record<string, unknown>): WireItem | null {
  if (!data.artifact_id) return null;
  const event = { ...data, type: "user_artifact", id: data.publish_id } as StreamEvent;
  const [item] = toWire(transcriptReducer(emptyTranscript, { type: "event", id: id ?? "", event }).items);
  return item ? wireItem(id, "user_artifact", { input: item.input, attachments: item.attachments }) : null;
}

function compactInput(data: Record<string, unknown>): Record<string, unknown> | null {
  const input: Record<string, unknown> = {};
  const trigger = asString(data.compact_trigger);
  if (trigger === "manual" || trigger === "auto") input.compact_trigger = trigger;
  for (const key of ["pre_tokens", "post_tokens"]) {
    const value = asNumber(data[key]);
    if (value !== null && value > 0) input[key] = value;
  }
  return Object.keys(input).length > 0 ? input : null;
}

// Bir hatanın yapılandırılmış alanları (L1: kullanım limiti kartı) backend'de de öğenin `input`'unda durur; defter
// satırından aynı biçim üretilir. Alanı olmayan (eski ya da düz) hata `input`'suz kalır.
function errorInput(data: Record<string, unknown>): Record<string, unknown> | null {
  const fields = limitFieldsFromSnake(data);
  if (!fields.code && !fields.errorClass) return null;
  return limitFieldsToSnake(fields);
}

function stripLegacyPrefix(itemId: string | null): string | undefined {
  if (!itemId) return undefined;
  return itemId.startsWith(LEGACY_ID_PREFIX) ? itemId.slice(LEGACY_ID_PREFIX.length) : itemId;
}

// Bir item satırının (tam anlık görüntü) wire karşılığı; tanınmayan tür null.
function itemToWire(id: string | undefined, data: Record<string, unknown>): WireItem | null {
  const type = asString(data.type);
  const text = asString(data.text);
  switch (type) {
    case "text": case "thinking":
      // What a native request streamed before it failed and was sent again (provider_retry): taken back.
      if (asString(data.status) === "canceled") return null;
      return wireItem(id, type, { text: text ?? "" });
    case "stopped":
      return wireItem(id, type, { text: text ?? "" });
    case "fast_warning": {
      // The model's notice to the person (H7.3a, NotifyUser) is journaled as a notice line with its notice_id: it is
      // chat-core's user_notice item, its fields in `input` as toWire stores them.
      const noticeId = asString(data.notice_id);
      if (noticeId) return wireItem(id, "user_notice", { text: text ?? "", input: noticeInput(noticeId, data) });
      const sent = userFileItem(id, data) ?? userArtifactItem(id, data);
      if (sent) return sent;
      // An account switch notice keeps its accounts and reason (L1) in `input`, as chat-core toWire does. One
      // without them loses the account ids its line carries.
      const input = accountSwitchInput(data.input);
      return wireItem(id, type, { text: input ? text ?? "" : accountlessNoticeText(text ?? ""), input });
    }
    case "tool_call": {
      const status = asString(data.status);
      const finished = status === "completed" || status === "error";
      const isError = data.is_error === true || status === "error";
      return wireItem(id, "tool", {
        tool: asString(data.tool) ?? "",
        input: data.input ?? null,
        output: finished ? asString(data.output) ?? "" : null,
        is_error: finished ? isError : null,
      });
    }
    case "error":
      return wireItem(id, "error", { text: asString(data.message) ?? text ?? "", input: errorInput(data) });
    case "image_generation": {
      // Defterde yalnız ek kimliği, adı ve mime'ı var; boyut/genişlik/yükseklik yok. Bu yüzden `size: 0` yer tutucudur,
      // yalnız id/name/mime anlamlıdır (çizimde gerçek ek backend öğesinden devralınır, bkz. decideHistorySource).
      const attachmentId = asString(data.attachment_id);
      const attachments = attachmentId
        ? [{ id: attachmentId, name: asString(data.attachment_name) ?? "", mime: asString(data.attachment_mime) ?? "", kind: "image", size: 0 }]
        : undefined;
      return wireItem(id, "image", { text, ...(attachments ? { attachments: attachments as unknown as WireItem["attachments"] } : {}) });
    }
    case "done":
      return wireItem(id, "done", { cost_usd: asNumber(data.cost_usd), input_tokens: asNumber(data.input_tokens),
        output_tokens: asNumber(data.output_tokens), input: doneInput(data) });
    case "compact":
      return wireItem(id, "compact", { input: compactInput(data) });
    default:
      return null; // approval, waiting_account, session ve gelecekteki türler
  }
}

// Yakalamada bir item'ın son biçimi: defter sınırında kırpılmış içerik işaretlenir (araçta çıktı, metinde metin);
// yeniden başlatmada yarıda kalan araç (`canceled`) bitmiş bir hata olarak durur, sonsuza dek "sürüyor" görünmez.
function catchUpItem(item: WireItem, data: Record<string, unknown>): WireItem {
  if (item.kind === "tool" && asString(data.status) === "canceled") {
    return { ...item, output: asString(data.output) ?? "", is_error: true };
  }
  if (data.truncated !== true) return item;
  if (item.kind === "tool") return item.output === null ? item : { ...item, output: markTruncated(item.output) };
  if (item.kind === "text" || item.kind === "thinking") return { ...item, text: markTruncated(item.text) };
  return item;
}

// Defterden yakalamanın (VPS-2b) gösterdiği işaretler. Gölge okuması ve geçmiş kararı bunları hiç üretmez.
export const JOURNAL_TRUNCATED_SUFFIX = "\n… (kısaltıldı)";
export const JOURNAL_GAP_TEXT = tKey("Turun bu bölümü sunucuda kaydedilemedi.");
export const JOURNAL_INTERRUPTED_TEXT = tKey("Sunucu yeniden başladığı için tur yarıda kaldı.");
export const JOURNAL_TIMEOUT_TEXT = tKey("Tur zaman aşımına uğradı.");
export const JOURNAL_ERROR_TEXT = tKey("Tur bir hatayla bitti.");

/** Tek bir turu döküme yazmak için okuma (defterden yakalama, VPS-2b). Verilirse projeksiyon gölge karşılaştırmasının
 *  atladığını da gösterir: `gap` satırı tek satırlık not, kırpılmış (truncated) içerik işaretli, yarıda kalan araç
 *  bitmiş (hata), `interrupted` / `timeout` / öğesiz `error` bitişi bir hata öğesi. Kimlikler turun önekini taşır.
 *  `onSkip`: görünür bir öğe vermeyen her satır bildirilir. `known` doğruysa satır bilerek görünmezdir (aşağıdaki
 *  listeler); yanlışsa satır projekte edilemedi (zarfı ya da verisi bozuk / eksik, aynı öğe ikinci kez geliyor,
 *  türü / bitiş nedeni bilinmiyor) ve çağıran
 *  sayfayı yazmamalıdır. Gölge okuması ve geçmiş kararı bunu vermez; onların çıktısı değişmez. */
export interface JournalCatchUpProjection { turnId: string; onSkip?: (skip: JournalCatchUpSkip) => void }
export interface JournalCatchUpSkip { seq: number; reason: string; known: boolean }

/** Bilerek görünmez item türleri: onay kartı ve bekleme işareti canlı durumdur, `session` her turun başında yazılan
 *  CLI oturum kimliğidir; hiçbirinin dökümde karşılığı yoktur (itemToWire null). */
export const CATCH_UP_INVISIBLE_ITEM_TYPES: ReadonlySet<string> = new Set(["approval", "waiting_account", "session"]);
/** Gateway'in yazdığı bitiş nedenleri (chatjournal.Term*). */
const TERMINAL_REASONS = new Set(["done", "error", "stopped", "timeout", "interrupted"]);

const markTruncated = (value: string | null | undefined) => `${value ?? ""}${JOURNAL_TRUNCATED_SUFFIX}`;

// Yakalamada satır verisinin alan tipleri. Gateway boş alanı yazmaz (omitempty): yoksa (ya da null) geçer, varsa
// doğru tipte olmalı. Görünür türlerin gösterime giren alanları denetlenir; bozuksa satırın nedeni döner.
const optional = (check: (value: unknown) => boolean) => (value: unknown) => value === undefined || value === null || check(value);
const optString = optional((value) => typeof value === "string");
const optNumber = optional((value) => typeof value === "number" && Number.isFinite(value));
const optBoolean = optional((value) => typeof value === "boolean");
const optRecord = optional(isRecord);
const optStrings = optional((value) => Array.isArray(value) && value.every((entry) => typeof entry === "string"));
const fieldsOk = (data: Record<string, unknown>, checks: Record<string, (value: unknown) => boolean>) =>
  Object.entries(checks).every(([key, check]) => check(data[key]));

const ITEM_FIELDS: Record<string, Record<string, (value: unknown) => boolean>> = {
  text: { text: optString, status: optString },
  thinking: { text: optString, status: optString },
  stopped: { text: optString },
  fast_warning: { text: optString, input: optRecord, notice_id: optString, title: optString, at: optString,
    file_id: optString, caption: optString, artifact_id: optString, publish_id: optString },
  tool_call: { tool: optString, status: optString, output: optString, is_error: optBoolean },
  error: { message: optString, text: optString, code: optString, error_class: optString, retry_at: optString,
    retry_source: optString, limit_window: optString, account: optString, brand: optString, has_fallback: optBoolean },
  image_generation: { text: optString, attachment_id: optString, attachment_name: optString, attachment_mime: optString },
  done: { cost_usd: optNumber, input_tokens: optNumber, output_tokens: optNumber, context_tokens: optNumber, context_window: optNumber },
  compact: { compact_trigger: optString, pre_tokens: optNumber, post_tokens: optNumber },
};

function catchUpDataProblem(kind: unknown, data: Record<string, unknown>): string | null {
  if (kind === "user_message") {
    return fieldsOk(data, { text: optString, truncated: optBoolean, mid_turn: optBoolean, input_id: optString,
      attachment_ids: optStrings }) ? null : "bad_data";
  }
  if (kind === "terminal") {
    if (typeof data.reason !== "string" || !TERMINAL_REASONS.has(data.reason)) return "unknown_reason";
    return fieldsOk(data, { message: optString, cost_usd: optNumber, input_tokens: optNumber, output_tokens: optNumber,
      context_tokens: optNumber, context_window: optNumber }) ? null : "bad_data";
  }
  if (kind === "item") {
    const type = data.type;
    if (typeof type !== "string") return "unknown_type";
    if (CATCH_UP_INVISIBLE_ITEM_TYPES.has(type)) return null;
    const checks = ITEM_FIELDS[type];
    if (!checks) return "unknown_type";
    // A line of files handed to the person (file_id) has to name each of them readably.
    if (type === "fast_warning" && data.file_id && (!Array.isArray(data.files) || data.files.length === 0
      || sentFiles(data.files).length !== data.files.length)) return "bad_data";
    // A line of a page shown to the person (artifact_id) has to name a version of it and its file.
    if (type === "fast_warning" && data.artifact_id && !userArtifactItem(undefined, data)) return "bad_data";
    return fieldsOk(data, { ...checks, truncated: optBoolean }) ? null : "bad_data";
  }
  return null;
}

// Yakalamada satır zarfının projeksiyonun okuduğu alanları (epoch / seq zarf süzgecinde, kind tür dallarında
// denetlenir). Gateway boş alanı yazmaz (omitempty): yoksa geçer, varsa doğru tipte olmalı. `revision` bir pozitif
// tam sayıdır (yoksa 1 sayılır); `item_id` her item satırında boş olmayan dizgidir (gateway hep yazar, öğenin
// kimliği ve revizyon eşleştirmesi ondan). Bozuk zarf "bilerek görünmez" sayılmaz: satırın nedeni döner.
function catchUpEnvelopeProblem(row: JournalRow): string | null {
  const { revision, item_id: itemId, turn_id: turnId, client_message_id: clientMessageId, data } = row;
  if (revision !== undefined && !(typeof revision === "number" && Number.isSafeInteger(revision) && revision > 0)) return "bad_revision";
  if (row.kind === "item" ? typeof itemId !== "string" || itemId === "" : itemId !== undefined && typeof itemId !== "string") {
    return "bad_item_id";
  }
  if (turnId !== undefined && typeof turnId !== "string") return "bad_turn_id";
  if (clientMessageId !== undefined && typeof clientMessageId !== "string") return "bad_client_message_id";
  if (data !== undefined && (!isRecord(data) || Array.isArray(data))) return "bad_data";
  return null;
}

// En büyük değer (boşsa null). Döngüyle: büyük bir dizide `Math.max(...dizi)` yığını taşırır.
function maxOf(values: number[]): number | null {
  let max: number | null = null;
  for (const value of values) if (max === null || value > max) max = value;
  return max;
}

// Saf: defter satırlarını mevcut epoch için seq sırasıyla WireItem'a çevirir. Bir item
// ilk göründüğü yerde durur, içeriği en yüksek revizyondan gelir. Bilinmeyen satır
// türleri ve bozuk alanlar sessizce atlanır; asla fırlatmaz.
export function projectJournalRows(rows: unknown, catchUp?: JournalCatchUpProjection): WireItem[] {
  try {
    if (!Array.isArray(rows)) return [];
    const valid = rows.filter((row): row is JournalRow => isRecord(row) && asNumber(row.seq) !== null);
    const epochs = valid.map((row) => asNumber(row.epoch)).filter((epoch): epoch is number => epoch !== null);
    const current = maxOf(epochs);
    const inEpoch = valid.filter((row) => current === null || asNumber(row.epoch) === current)
      .sort((a, b) => (a.seq as number) - (b.seq as number));
    const report = (seq: number, reason: string, known: boolean) => { catchUp?.onSkip?.({ seq, reason, known }); };
    // Zarfı tutmayan (kayıt değil, seq'siz) ya da başka epoch'tan satırlar da yakalamada bildirilir.
    if (inEpoch.length !== rows.length) report(-1, "bad_row", false);

    // Durdurulan turlar: terminal satırı `stopped`; o turun iptal hatası ayrı bir hata öğesi olarak gösterilmez.
    const stoppedTurns = new Set<string>();
    for (const row of inEpoch) {
      const turn = asString(row.turn_id);
      if (turn && row.kind === "terminal" && isRecord(row.data) && row.data.reason === "stopped") stoppedTurns.add(turn);
    }

    const slots: { seq: number; item: WireItem | null; revision: number; itemId: string | null }[] = [];
    const byItem = new Map<string, number>();
    for (const row of inEpoch) {
      const seq = row.seq as number;
      const data = isRecord(row.data) ? row.data : null;
      if (catchUp) {
        // Yakalamada bozuk zarflı, verisiz (gap dışında) ya da bozuk verili satır bildirilir; aşağıdaki dönüştürme
        // yine de sürer.
        const envelope = catchUpEnvelopeProblem(row);
        if (envelope) report(seq, envelope, false);
        if (!data && row.kind !== "gap") report(seq, "no_data", false);
        const problem = data ? catchUpDataProblem(row.kind, data) : null;
        if (problem) report(seq, problem, false);
      }
      if (row.kind === "user_message" && data) {
        // A mid-turn row (N41) has no client_message_id: its id is the one the client gave the message.
        const midTurn = data.mid_turn === true;
        const id = asString(row.client_message_id) || (midTurn ? asString(data.input_id) : undefined)
          || stripLegacyPrefix(asString(row.item_id));
        // Defter yalnız ek kimliklerini tutar (ad/mime/boyut yok); yer tutucu alanlar yalnız kimlik karşılaştırması içindir.
        const attachmentIds = Array.isArray(data.attachment_ids) ? data.attachment_ids.filter((value): value is string => typeof value === "string") : [];
        const attachments = attachmentIds.length > 0
          ? attachmentIds.map((attachmentId) => ({ id: attachmentId, name: "", mime: "", kind: "image", size: 0 }))
          : undefined;
        const text = asString(data.text) ?? "";
        slots.push({ seq, revision: 0, itemId: null, item: wireItem(id, "user", {
          text: catchUp && data.truncated === true ? markTruncated(text) : text, ...(midTurn ? { input: { mid_turn: true } } : {}),
          ...(attachments ? { attachments: attachments as unknown as WireItem["attachments"] } : {}) }) });
      } else if (row.kind === "item" && data) {
        const itemId = asString(row.item_id);
        const revision = asNumber(row.revision) ?? 1;
        const canceled = data.type === "error" && data.message === CANCEL_MESSAGE && stoppedTurns.has(asString(row.turn_id) ?? "");
        const plain = canceled ? null : itemToWire(stripLegacyPrefix(itemId), data);
        const item = plain && catchUp ? catchUpItem(plain, data) : plain;
        if (catchUp && !item) {
          // Öğe vermeyen her item satırı: bilerek görünmez olanlar adıyla, gerisi projekte edilemedi.
          const type = asString(data.type) ?? "";
          if (canceled) report(seq, "stop_cancel", true);
          else if ((type === "text" || type === "thinking") && asString(data.status) === "canceled") report(seq, "retracted", true);
          else if (CATCH_UP_INVISIBLE_ITEM_TYPES.has(type)) report(seq, "invisible_type", true);
          else report(seq, "unknown_type", false);
        }
        const at = itemId ? byItem.get(itemId) : undefined;
        if (catchUp && at !== undefined) {
          // Gateway'in tur sayfası her öğeyi son revizyonuyla bir kez verir: ikinci satır (azalan, yinelenen ya da
          // artan revizyon) sayfanın tutmadığını gösterir; hangisinin güncel olduğu bilinemez, sayfa yazılmaz.
          report(seq, "duplicate_item", false);
        } else if (at === undefined) {
          if (itemId) byItem.set(itemId, slots.length);
          slots.push({ seq, item, revision, itemId });
        } else if (revision >= slots[at].revision) {
          slots[at] = { ...slots[at], item, revision };
        } else {
          report(seq, "superseded", true); // aynı öğenin daha yeni revizyonu zaten yerinde
        }
      } else if (row.kind === "terminal" && data) {
        // Canlı turun bitişi. Defter akış olayının seq'ini taşımaz, bu yüzden id backend'inkiyle (`turn:<tur>:<seq>`)
        // birebir olmaz; `turn:<tur>:` öneki korunur (chat-turn-recovery turun bittiğini bu önekle anlar).
        const turn = asString(row.turn_id);
        if (data.reason === "done") {
          slots.push({ seq, revision: 0, itemId: null, item: wireItem(turn ? `${TURN_ID_PREFIX}${turn}:done` : undefined, "done", {
            cost_usd: asNumber(data.cost_usd), input_tokens: asNumber(data.input_tokens), output_tokens: asNumber(data.output_tokens),
            input: doneInput(data) }) });
        } else if (data.reason === "stopped") {
          slots.push({ seq, revision: 0, itemId: null, item: wireItem(turn ? `${TURN_ID_PREFIX}${turn}:stopped` : undefined, "stopped", { text: USER_STOPPED_TEXT }) });
        } else if (catchUp && turn) {
          // Yakalamada durdurulmamış her bitiş görünür: hata öğesi yoksa bitişin kendisi bir hata satırı olur.
          const text = data.reason === "interrupted" ? JOURNAL_INTERRUPTED_TEXT
            : data.reason === "timeout" ? JOURNAL_TIMEOUT_TEXT : asString(data.message) || JOURNAL_ERROR_TEXT;
          const hasError = slots.some((slot) => slot.item?.kind === "error");
          if (data.reason === "interrupted" || !hasError) {
            slots.push({ seq, revision: 0, itemId: null, item: wireItem(`${TURN_ID_PREFIX}${turn}:${data.reason === "interrupted" ? "interrupted" : "end"}`, "error", { text }) });
          } else {
            report(seq, "end_in_error", true); // bitiş, turun zaten görünen hata öğesiyle anlatılıyor
          }
        } else if (catchUp) {
          report(seq, "no_turn", false);
        }
      } else if (row.kind === "gap" && catchUp) {
        slots.push({ seq, revision: 0, itemId: null, item: wireItem(`${TURN_ID_PREFIX}${catchUp.turnId}:gap-${seq}`, "fast_warning", { text: JOURNAL_GAP_TEXT }) });
      } else if (catchUp && data && row.kind !== "user_message" && row.kind !== "item" && row.kind !== "terminal") {
        report(seq, "unknown_kind", false); // verisiz satır yukarıda bildirildi
      }
      // epoch, gap (yakalama dışında) ve bilinmeyen türler: atlanır
    }
    return slots.flatMap((slot) => (slot.item ? [slot.item] : []));
  } catch {
    return [];
  }
}

type Sender = (method: "GET" | "POST", path: string, body?: unknown) => Promise<unknown>;

const defaultSend: Sender = (method, path, body) => apiJson<unknown>("gateway", method, path, body, 30_000);
const defaultLog = (message: string) => console.info(message);

interface PageView {
  ok: boolean;
  epoch: number | null;
  rows: unknown[];
  more: boolean;
  nextSeq: number | null;
}

function pageOf(raw: unknown): PageView | null {
  if (!isRecord(raw)) return null;
  if (raw.ok !== true || !Array.isArray(raw.rows)) return { ok: false, epoch: null, rows: [], more: false, nextSeq: null };
  const next = isRecord(raw.next) ? asNumber(raw.next.seq) : null;
  const last = raw.rows.length > 0 ? asNumber((raw.rows[raw.rows.length - 1] as JournalRow | null)?.seq) : null;
  return {
    ok: true,
    epoch: asNumber(raw.epoch),
    rows: raw.rows,
    more: (raw.has_more ?? raw.more) === true,
    nextSeq: next ?? asNumber(raw.next_seq) ?? last,
  };
}

// Mevcut epoch'un tüm satırlarını sayfa sayfa çeker. Reset yanıtı ya da epoch değişimi
// gelirse baştan (epoch=0/after_seq=0) bir kez daha dener; yine olmazsa, sayfa sınırı
// aşılırsa ya da imleç ilerlemezse null. Aktarım hataları (send fırlatırsa) çağırana gider.
export async function readJournalItems(send: Sender, conversation: string): Promise<unknown[] | null> {
  const base = `/v1/chat/conversations/${conversation}/items`;
  for (let attempt = 0; attempt < 2; attempt++) {
    const rows: unknown[] = [];
    let epoch = 0;
    let after = 0;
    let reset = false;
    for (let pages = 0; pages < MAX_READ_PAGES; pages++) {
      const page = pageOf(await send("GET", `${base}?epoch=${epoch}&after_seq=${after}&limit=${PAGE_LIMIT}`));
      if (!page || !page.ok || page.epoch === null || (epoch !== 0 && page.epoch !== epoch)) { reset = true; break; }
      epoch = page.epoch;
      rows.push(...page.rows);
      if (!page.more) return rows;
      if (page.nextSeq === null || page.nextSeq <= after) return null;
      after = page.nextSeq;
    }
    if (!reset) return null; // sayfa sınırı
  }
  return null;
}

export interface ProjectionComparison {
  equal: boolean;
  counts: { backend: number; projected: number };
  // Yalnız konum ve alan adı; içerik asla dönmez.
  firstDiff?: { index: number; field: "count" | "kind" | "id" | "text_length" };
}

const normalizedKind = (kind: string) => (kind === "room_update" ? "user" : kind);

// Kimlikler iki tarafta birebir üretilemez: `stopped` için (arayüz rastgele id verir) yalnızca tür karşılaştırılır;
// `turn:<tur>:<n>` kimliklerinde backend n'i olay seq'inden, defter kalem sayacından alır ve ilk çok-olaylı kalemden
// sonra ayrışırlar, bu yüzden yalnız `turn:<tur>:` öneki (hizalama kontrolü) karşılaştırılır. Diğer kimlikler birebir.
function sameId(kind: string, a: string, b: string): boolean {
  if (kind === "stopped") return true;
  if (a.startsWith(TURN_ID_PREFIX) && b.startsWith(TURN_ID_PREFIX)) {
    return a.split(":").slice(0, 2).join(":") === b.split(":").slice(0, 2).join(":");
  }
  return a === b;
}

// Eski istemcinin kaydettiği backend satırında hesap değişimi metni kimliklerle durur, projeksiyonda ise güvenli
// metin vardır: iki taraf da güvenli biçimde karşılaştırılır.
const comparableText = (item: WireItem) => item.kind === "fast_warning"
  ? accountlessNoticeText(item.text ?? "") : item.text ?? "";

// Saf: id / kind / metin uzunluğu düzeyinde karşılaştırır. Onay kartı ve bekleme işareti
// canlı durumdur, backend tarafında da çıkarılır.
export function compareProjection(backendItems: WireItem[], projected: WireItem[]): ProjectionComparison {
  const backend = backendItems.filter((item) => !NOT_JOURNALED.has(item.kind));
  const counts = { backend: backend.length, projected: projected.length };
  const common = Math.min(backend.length, projected.length);
  for (let index = 0; index < common; index++) {
    const a = backend[index];
    const b = projected[index];
    if (normalizedKind(a.kind) !== normalizedKind(b.kind)) return { equal: false, counts, firstDiff: { index, field: "kind" } };
    if (!sameId(a.kind, a.id ?? "", b.id ?? "")) return { equal: false, counts, firstDiff: { index, field: "id" } };
    if (comparableText(a).length !== comparableText(b).length) return { equal: false, counts, firstDiff: { index, field: "text_length" } };
  }
  if (backend.length !== projected.length) return { equal: false, counts, firstDiff: { index: common, field: "count" } };
  return { equal: true, counts };
}

export type ShadowReadOutcome =
  | "disabled" | "no_capability" | "remote" | "already_attempted" | "turn_active"
  | "unreadable" | "equal" | "different" | "failed";

const attemptedInThisRun = new Set<number>();

export function journalShadowReadEnabled(): boolean {
  try { return localStorage.getItem(JOURNAL_SHADOW_READ_FLAG) === "1"; } catch { return false; }
}

export interface ShadowReadOptions {
  sessionId: number;
  items: WireItem[];
  meta: GatewayMeta | null;
  isTurnActive: () => boolean;
  enabled: boolean;
  send?: Sender;
  log?: (message: string) => void;
  attempted?: Set<number>;
}

function failureClass(error: unknown): string {
  const status = (error as { status?: unknown } | null)?.status;
  return typeof status === "number" && status > 0 ? String(status) : t("ağ");
}

// Sohbet geçmişi yüklendikten (ve eski geçmiş aktarıldıktan) sonra çağrılır. Sohbet
// başına oturumda en fazla bir kez dener; asla fırlatmaz, içerik loglamaz.
export async function shadowReadHistory(options: ShadowReadOptions): Promise<ShadowReadOutcome> {
  const outcome = await runShadowRead(options);
  // Yalnız gerçekten karşılaştırılan ya da denenen sonuçlar sayılır; erken çıkışlar (kapalı, uzak, tekrar...) sayılmaz.
  if (outcome === "equal" || outcome === "different" || outcome === "unreadable" || outcome === "failed") recordJournalStat("shadow", outcome);
  return outcome;
}

async function runShadowRead(options: ShadowReadOptions): Promise<ShadowReadOutcome> {
  const { sessionId, items, meta, isTurnActive, enabled } = options;
  const send = options.send ?? defaultSend;
  const log = options.log ?? defaultLog;
  const attempted = options.attempted ?? attemptedInThisRun;
  const say = (message: string) => { try { log(message); } catch { /* log yutulur */ } };
  try {
    if (!enabled) return "disabled";
    if (!meta || !meta.capabilities.includes("chat.journal")) return "no_capability";
    // Eldeki meta bu bilgisayarın gateway'ine ait; kayıtlı sunucudaki sohbet için hiçbir şey bilinmiyor.
    if (decodeSessionId(sessionId).target !== LOCAL_ENV) return "remote";
    if (attempted.has(sessionId)) return "already_attempted";
    if (isTurnActive()) return "turn_active";
    attempted.add(sessionId);

    let rows: unknown[] | null;
    try {
      rows = await readJournalItems(send, journalConversationId(sessionId));
    } catch (error) {
      say(t("Defter gölge okuması başarısız ({failureClass}).", { failureClass: failureClass(error) }));
      return "failed";
    }
    if (isTurnActive()) {
      attempted.delete(sessionId); // tur sırasında okunan defter bayat; sohbet bir sonraki açılışta yeniden denenir
      return "turn_active";
    }
    if (!rows) {
      say(t("Defter gölge okuması: defter okunamadı."));
      return "unreadable";
    }
    const result = compareProjection(items, projectJournalRows(rows));
    const { backend, projected } = result.counts;
    if (result.equal) {
      say(t("Defter gölge okuması: eşit (backend {backend}, defter {projected}).", { backend, projected }));
      return "equal";
    }
    const diff = result.firstDiff;
    say(t("Defter gölge okuması: fark (backend {backend}, defter {projected}, ilk fark #{index} {field}).", { backend, projected, index: diff?.index, field: diff?.field }));
    return "different";
  } catch (error) {
    say(t("Defter gölge okuması başlatılamadı ({failureClass}).", { failureClass: failureClass(error) }));
    return "failed";
  }
}

export function resetShadowReadAttemptsForTests(): void {
  attemptedInThisRun.clear();
}

// R2: defter geçmişi ekrana çizilir, ama yalnız her şey kanıtlıysa; aksi halde backend geçmişi.
export const JOURNAL_READ_FLAG = "amadeus.journalRead";
// Karar (import + okuma) bu süreyi aşarsa sohbet backend geçmişiyle açılır; gecikmiş sonuç atılır.
export const JOURNAL_READ_TIMEOUT_MS = 2000;

export function journalReadEnabled(): boolean {
  try { return localStorage.getItem(JOURNAL_READ_FLAG) === "1"; } catch { return false; }
}

export type HistorySource = "journal" | "backend";
export type HistoryReason =
  | "disabled" | "no_capability" | "remote" | "turn_active" | "failed"
  | "unreadable" | "empty" | "unproven" | "different" | "journal";

export interface HistoryDecision {
  source: HistorySource;
  items: WireItem[];
  reason: HistoryReason;
}

export interface HistoryDecisionOptions {
  sessionId: number;
  items: WireItem[];
  meta: GatewayMeta | null;
  isTurnActive: () => boolean;
  enabled: boolean;
  send?: Sender;
  log?: (message: string) => void;
}

// Backend'de görünmemesi gereken türler: toWire (chat-core transcript.ts) onay ve bekleme öğelerini hiç saklamaz.
// Görünürlerse eski/bozuk veridir; geçmişi defterden çizmek yerine backend'e düşülür. Görsel, oda güncellemesi, araç
// çağrısı ve ekler artık kanıtlı: canlı ölçümde (gerçek gateway, sahte CLI) defterle eşleşti, strictlyEqual denetler.
const UNPROVEN_BACKEND_KINDS = new Set(["approval", "waiting_account"]);
// Defter projeksiyonunun backend'le birebir çıktığı kanıtlanan item türleri.
// `done`: eski sohbet import'u bitişi item olarak yazar; maliyet/token katı karşılaştırmada denetlenir.
// `tool_call`, `image_generation`: canlı ölçümle doğrulandı; alanları strictlyEqual karşılaştırır (kesilmişse `truncated` ile unproven).
// `approval`, `waiting_account`: backend saklamaz + projeksiyon atar (itemToWire null) + Go golden testi satır biçimini
// gösterir; canlıda uçtan uca denenmedi. Atıldıkları için çizilen geçmişi etkilemezler.
const PROVEN_ITEM_TYPES = new Set(["text", "thinking", "stopped", "fast_warning", "error", "done",
  "tool_call", "image_generation", "approval", "waiting_account"]);

// Saf: backend öğelerinde saklanmaması gereken tür var mı.
function backendHasUnproven(items: WireItem[]): boolean {
  return items.some((item) => UNPROVEN_BACKEND_KINDS.has(item.kind));
}

// Saf: mevcut epoch'un item satırlarında kesilmiş (truncated) ya da kanıtlanmamış türde olan var mı.
// projectJournalRows ile aynı epoch seçimi; bu tür satırlar projeksiyonda sessizce değişebilir.
function journalHasUnproven(rows: unknown): boolean {
  if (!Array.isArray(rows)) return true;
  const valid = rows.filter((row): row is JournalRow => isRecord(row) && asNumber(row.seq) !== null);
  const epochs = valid.map((row) => asNumber(row.epoch)).filter((epoch): epoch is number => epoch !== null);
  const current = maxOf(epochs);
  return valid.some((row) => {
    if ((current !== null && asNumber(row.epoch) !== current) || row.kind !== "item") return false;
    if (!isRecord(row.data)) return true;
    // `session` her Claude/Codex turunun başında yazılır; backend'de karşılığı yoktur ve projeksiyon da atar.
    if (row.data.type === "session") return false;
    return row.data.truncated === true || !PROVEN_ITEM_TYPES.has(asString(row.data.type) ?? "");
  });
}

// Maliyet backend'de SQLite REAL, gateway'de toplanarak üretilir: gerçek veride 0.025461 ile 0.025460999999999998 çıktı.
// Bu yüzden sayılar çok küçük bir mutlak toleransla eşit sayılır (token sayıları tamsayıdır, pratikte birebir).
const NUMBER_TOLERANCE = 1e-9;
const sameNumber = (a: number | null | undefined, b: number | null | undefined) =>
  a == null || b == null ? (a ?? null) === (b ?? null) : Math.abs(a - b) <= NUMBER_TOLERANCE;

// Anahtarları sıralı kanonik JSON; null ile undefined eşittir.
function canonicalJson(value: unknown): string {
  const walk = (node: unknown): unknown => {
    if (Array.isArray(node)) return node.map(walk);
    if (isRecord(node)) return Object.fromEntries(Object.keys(node).sort().map((key) => [key, walk(node[key])]));
    return node ?? null;
  };
  return JSON.stringify(walk(value));
}

const attachmentsOf = (item: WireItem): { id: string; name: string; mime: string }[] =>
  Array.isArray(item.attachments) ? item.attachments.map((a) => ({ id: String(a.id ?? ""), name: String(a.name ?? ""), mime: String(a.mime ?? "") })) : [];

function sameAttachmentIds(a: WireItem, b: WireItem): boolean {
  const left = attachmentsOf(a);
  const right = attachmentsOf(b);
  return left.length === right.length && left.every((attachment, index) => attachment.id === right[index].id);
}

// Görselde defterde yalnız id/name/mime var; backend ekiyle bu üçü eşit olmalı.
function sameImageAttachment(a: WireItem, b: WireItem): boolean {
  const left = attachmentsOf(a);
  const right = attachmentsOf(b);
  if (left.length === 0) return right.length === 0;
  if (left.length !== 1 || right.length !== 1) return false;
  return left[0].id === right[0].id && left[0].name === right[0].name && left[0].mime === right[0].mime;
}

// Saf: compareProjection'ın üstüne aynı indekste tam metin, araç alanları, ek eşitliği ve done maliyet/token eşitliği. Çizilen öğe backend
// taban çizgisinden farklı bir satır üretirse kayıt yolu bunu yerel düzenleme sayar; bu yüzden metin de birebir olmalı.
// Kullanıcı içeriği yalnız bellekte karşılaştırılır, hiçbir yere yazılmaz.
function strictlyEqual(backendItems: WireItem[], projected: WireItem[]): boolean {
  if (!compareProjection(backendItems, projected).equal) return false;
  const backend = backendItems.filter((item) => !NOT_JOURNALED.has(item.kind));
  return backend.every((a, index) => {
    const b = projected[index];
    if (comparableText(a) !== comparableText(b)) return false;
    if (a.kind === "tool") {
      if ((a.tool ?? "") !== (b.tool ?? "") || canonicalJson(a.input) !== canonicalJson(b.input)
        || (a.output ?? null) !== (b.output ?? null)
        // Başarılı araç sonucunda arayüz `is_error`'u boş bırakır (null), defter `false` yazar: yalnız hata (`true`) anlamlıdır.
        || (a.is_error === true) !== (b.is_error === true)) return false;
    } else if (a.kind === "image") {
      if (!sameImageAttachment(a, b)) return false;
    } else if (a.kind === "user_file" || a.kind === "user_artifact") {
      if (!sameAttachmentIds(a, b)) return false;
    } else if (a.kind === "user" || a.kind === "room_update") {
      if (!sameAttachmentIds(a, b)) return false;
      // A mid-turn message (N41) read as a turn's opener (or the reverse) would regroup the turn: keep the backend's copy.
      if (isMidTurnUser(a) !== isMidTurnUser(b)) return false;
    }
    return a.kind !== "done" || (sameNumber(a.cost_usd, b.cost_usd) && sameNumber(a.input_tokens, b.input_tokens)
      && sameNumber(a.output_tokens, b.output_tokens));
  });
}

// Karar her sohbet açılışında verilir. Asla fırlatmaz; içerik loglamaz (yalnız sayı ve neden).
export async function decideHistorySource(options: HistoryDecisionOptions): Promise<HistoryDecision> {
  const decision = await runHistoryDecision(options);
  // Her karar bir kez sayılır; kapalı bayrak karar sayılmaz.
  if (decision.reason !== "disabled") recordJournalStat("read", decision.reason);
  return decision;
}

async function runHistoryDecision(options: HistoryDecisionOptions): Promise<HistoryDecision> {
  const { sessionId, items, meta, isTurnActive, enabled } = options;
  const send = options.send ?? defaultSend;
  const log = options.log ?? defaultLog;
  const finish = (reason: HistoryReason, projected: WireItem[] | null = null): HistoryDecision => {
    try { log(t("Defter okuması: {reason} (backend {itemsLength}, defter {projectedLength}).", { reason, itemsLength: items.length, projectedLength: projected?.length ?? 0 })); } catch { /* log yutulur */ }
    return projected ? { source: "journal", items: projected, reason } : { source: "backend", items, reason };
  };
  try {
    if (!enabled) return finish("disabled");
    if (!meta || !meta.capabilities.includes("chat.journal")) return finish("no_capability");
    if (decodeSessionId(sessionId).target !== LOCAL_ENV) return finish("remote");
    if (isTurnActive()) return finish("turn_active");

    let rows: unknown[] | null;
    try {
      rows = await readJournalItems(send, journalConversationId(sessionId));
    } catch (error) {
      try { log(t("Defter okuması başarısız ({failureClass}).", { failureClass: failureClass(error) })); } catch { /* log yutulur */ }
      return { source: "backend", items, reason: "failed" };
    }
    if (isTurnActive()) return finish("turn_active"); // tur sırasında okunan defter bayat
    if (!rows) return finish("unreadable");

    const projected = projectJournalRows(rows);
    if (projected.length === 0) return finish("empty"); // defter boşsa ya da backend de boşsa çizilecek bir şey yok
    if (backendHasUnproven(items) || journalHasUnproven(rows)) return finish("unproven");
    if (!strictlyEqual(items, projected)) return finish("different");

    // Kayıt yolu yerel transkripti backend taban çizgisiyle üç yollu birleştirir. `done`/`stopped` kimlikleri iki
    // tarafta farklı olduğundan defterin kimliği taban çizgisinde olmayan yeni bir öğe gibi eklenir ve backend'de
    // çift kayıt yaratırdı; bu yüzden her öğe aynı indeksteki backend öğesinin kimliğini taşır.
    // Defterde olmayan zengin alanlar da backend öğesinden devralınır (kayıt yolu taban çizgisiyle satır satır eşleşsin):
    // oda güncellemesinin türü ve `input`'u, ekler (boyut/genişlik/yükseklik/tür defterde yok), `is_error` ve metnin yazımı ("" / null).
    return finish("journal", projected.map((item, index) => {
      const source = items[index];
      if (!source) return item;
      return {
        ...item,
        ...(source.id ? { id: source.id } : {}),
        // `is_error` kayıt taban çizgisinde `?? null` ile normalize edilir (görselde false, başarılı araçta null olabilir);
        // defterdeki türetilmiş değer farklı olsa bile çizilen satır taban çizgisiyle aynı kalmalı.
        is_error: source.is_error ?? null,
        // Metin eşitliği doğrulandı; "" ile null taban çizgisinde ayrı satırdır, backend'inki aynen korunur.
        text: source.text ?? null,
        // Maliyet/token değerleri de backend'inkiyle aynen taşınır (tolerans içindeki fark taban çizgisinde ayrı satır olurdu).
        ...(source.kind === "done" ? { cost_usd: source.cost_usd ?? null, input_tokens: source.input_tokens ?? null,
          output_tokens: source.output_tokens ?? null } : {}),
        // Bağlam/sıkıştırma sayıları `input`'ta durur; backend'deki satır aynen kalır (eski bir `done`'a defterden sayı
        // eklemek, kayıt yolunda o satırdan itibaren yeniden yazma demek olurdu).
        ...(source.kind === "done" || source.kind === "compact" ? { input: source.input ?? null } : {}),
        // Hata alanları da (L1) backend satırındaki gibi kalır; otomatik devam mesajının işareti yalnız backend'de var.
        ...(source.kind === "error" && item.kind === "error" ? { input: source.input ?? null } : {}),
        ...(source.kind === "user" && (autoResumeKindOf(source) || isWakeupTurn(source)) ? { input: source.input } : {}),
        ...(source.kind === "user_file" || source.kind === "user_artifact" ? { input: source.input ?? null } : {}),
        ...(source.kind === "room_update" ? { kind: "room_update", input: source.input } : {}),
        ...(Array.isArray(source.attachments) && source.attachments.length > 0 ? { attachments: source.attachments } : {}),
      };
    }));
  } catch (error) {
    try { log(t("Defter okuması başlatılamadı ({failureClass}).", { failureClass: failureClass(error) })); } catch { /* log yutulur */ }
    return { source: "backend", items, reason: "failed" };
  }
}
