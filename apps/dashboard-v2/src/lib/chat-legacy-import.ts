import { apiJson } from "@/lib/api";
import { LOCAL_ENV } from "@/lib/connection-client";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { decodeSessionId } from "@/lib/session-ref";
import { journalConversationId } from "@/lib/chat-journal-ids";
import type { WireItem } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

// Eski sohbetlerin deftere tembel aktarımı. Sohbetler backend'in chat_messages
// tablosunda yaşar, gateway oraya erişemez; geçmişi yükleyen taraf (burası)
// gateway'e bir kez yollar, gateway bunu yeni bir `legacy_import` epoch'u yapar.
// Hiçbir şeyi bloklamaz: çağıran `void importLegacyHistory(...)` der, hatalar
// yutulur ve içeriksiz loglanır. Defterden OKUMA bu dilimin kapsamı dışında.

export const LEGACY_IMPORT_SOURCE = "backend.chat_messages";
const SOURCE_VERSION = 1;
// Gateway gövdeyi 16 MiB ile sınırlar; altında kal. Geçmiş sığmazsa SON kısım gider.
export const MAX_IMPORT_BODY_BYTES = 12 << 20;
const BODY_OVERHEAD = 1024;
const HEAD_PAGE = 50;

// Defterin tutmadığı türler: onay kartı ve bekleme işareti canlı durumdur, geçmiş değil.
const NOT_JOURNALED = new Set(["approval", "waiting_account"]);

export interface LegacyImportBody {
  source: string;
  source_version: number;
  // Görülen toplam öğe sayısı ve son kimlik; gövde kesildiyse gateway'in tip'i bundan küçüktür.
  source_tip: { count: number; last_id: string };
  items: WireItem[];
}

const encoder = new TextEncoder();
const byteLength = (value: unknown) => encoder.encode(JSON.stringify(value)).length;

// Saf: backend'in kalıcı öğelerini gateway'in import gövdesine çevirir. Öğeler
// zaten wire biçimindedir; eşlemeyi gateway yapar.
export function legacyImportBody(items: WireItem[]): LegacyImportBody | null {
  const importable = items.filter((item) => typeof item.id === "string" && item.id !== "" && !NOT_JOURNALED.has(item.kind));
  if (importable.length === 0) return null;
  let budget = MAX_IMPORT_BODY_BYTES - BODY_OVERHEAD;
  let from = importable.length;
  while (from > 0) {
    const size = byteLength(importable[from - 1]) + 1;
    if (size > budget && from < importable.length) break;
    budget -= size;
    from -= 1;
  }
  return {
    source: LEGACY_IMPORT_SOURCE,
    source_version: SOURCE_VERSION,
    source_tip: { count: importable.length, last_id: importable[importable.length - 1].id as string },
    items: importable.slice(from),
  };
}

export interface JournalHead {
  // Mevcut epoch'un açılış nedeni (`session_created`, `legacy_import`...); defter boşsa null.
  reason: string | null;
  // Defterdeki ilk kullanıcı mesajının client_message_id'si; yoksa null.
  firstUserId: string | null;
}

// GET .../items ilk sayfasından defterin başı. Okunamayan ya da reset yanıtı null.
export function journalHeadOf(raw: unknown): JournalHead | null {
  if (typeof raw !== "object" || raw === null) return null;
  const body = raw as { ok?: unknown; rows?: unknown };
  if (body.ok !== true || !Array.isArray(body.rows)) return null;
  let reason: string | null = null;
  let firstUserId: string | null = null;
  for (const entry of body.rows) {
    if (typeof entry !== "object" || entry === null) continue;
    const row = entry as { kind?: unknown; data?: unknown; client_message_id?: unknown };
    if (row.kind === "epoch" && reason === null) {
      const data = row.data as { reason?: unknown } | null | undefined;
      if (typeof data?.reason === "string") reason = data.reason;
    }
    if (row.kind === "user_message" && firstUserId === null && typeof row.client_message_id === "string") {
      firstUserId = row.client_message_id;
    }
  }
  return { reason, firstUserId };
}

// Defter bu sohbetin geçmişini zaten taşıyorsa (aktarılmış ya da ilk mesajdan
// beri gölge yazılmış) göndermek gereksiz bir epoch açardı.
export function decideLegacyImport(items: WireItem[], head: JournalHead): "import" | "skip" {
  const firstUser = items.find((item) => item.kind === "user");
  if (!items.some((item) => !NOT_JOURNALED.has(item.kind))) return "skip";
  if (head.reason === "legacy_import") return "skip";
  if (firstUser?.id && head.firstUserId === firstUser.id) return "skip";
  return "import";
}

export type LegacyImportOutcome =
  | "no_capability" | "remote" | "already_attempted" | "turn_active" | "empty"
  | "skipped" | "covered" | "imported" | "failed";

type Sender = (method: "GET" | "POST", path: string, body?: unknown) => Promise<unknown>;

const attemptedInThisRun = new Set<number>();
const defaultSend: Sender = (method, path, body) => apiJson<unknown>("gateway", method, path, body, 30_000);
const defaultLog = (message: string) => console.warn(message);

export interface LegacyImportOptions {
  sessionId: number;
  items: WireItem[];
  // Gateway meta'sı; null/bilinmiyor = hiçbir şey yapma (gatewayHasCapability'nin tersi).
  meta: GatewayMeta | null;
  isTurnActive: () => boolean;
  send?: Sender;
  log?: (message: string) => void;
  attempted?: Set<number>;
}

function failureClass(error: unknown): string {
  const status = (error as { status?: unknown } | null)?.status;
  return typeof status === "number" && status > 0 ? String(status) : t("ağ");
}

// Sohbet geçmişi backend'den yüklendikten sonra çağrılır. Uygulama oturumunda
// sohbet başına en fazla bir kez dener; asla fırlatmaz, içerik loglamaz.
export async function importLegacyHistory(options: LegacyImportOptions): Promise<LegacyImportOutcome> {
  const { sessionId, items, meta, isTurnActive } = options;
  const send = options.send ?? defaultSend;
  const log = options.log ?? defaultLog;
  const attempted = options.attempted ?? attemptedInThisRun;
  try {
    if (!meta || !meta.capabilities.includes("chat.journal")) return "no_capability";
    // Eldeki meta bu bilgisayarın gateway'ine ait; kayıtlı sunucudaki sohbet için hiçbir şey bilinmiyor.
    if (decodeSessionId(sessionId).target !== LOCAL_ENV) return "remote";
    if (attempted.has(sessionId)) return "already_attempted";
    if (isTurnActive()) return "turn_active";
    const body = legacyImportBody(items);
    if (!body) return "empty";
    attempted.add(sessionId);

    const base = `/v1/chat/conversations/${journalConversationId(sessionId)}`;
    try {
      const head = journalHeadOf(await send("GET", `${base}/items?limit=${HEAD_PAGE}`));
      if (!head) return "skipped";
      if (decideLegacyImport(items, head) === "skip") return "covered";
      if (isTurnActive()) {
        attempted.delete(sessionId);
        return "turn_active";
      }
      await send("POST", `${base}/import`, body);
      return "imported";
    } catch (error) {
      if ((error as { status?: unknown } | null)?.status === 409) {
        attempted.delete(sessionId); // gateway'de tur sürüyor; sohbet bir sonraki açılışta yeniden denenir
        return "turn_active";
      }
      log(t("Eski sohbet deftere aktarılamadı ({failureClass}).", { failureClass: failureClass(error) }));
      return "failed";
    }
  } catch (error) {
    try { log(t("Eski sohbet aktarımı başlatılamadı ({failureClass}).", { failureClass: failureClass(error) })); } catch { /* log yutulur */ }
    return "failed";
  }
}

export function resetLegacyImportAttemptsForTests(): void {
  attemptedInThisRun.clear();
}
