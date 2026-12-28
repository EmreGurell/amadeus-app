import { ApiError, apiJson, type ChatSession, type Project } from "@/lib/api";
import type { GatewayMeta } from "@/lib/gateway-compat";
import type { WireItem } from "@/lib/transcript";
import { t } from "@amadeus/chat-core/i18n";

// Terminalde Claude Code ile başlayan bir sohbeti Amadeus'ta sürdürme (H8.5a).
// Gateway terminalin dosyasını yalnız okur; kopyayı seçilen hesabın config
// dizinine yeni bir kimlikle koyar (POST /v1/claude-sessions/{id}/import) ve
// görünen geçmişi döndürür. Burası o geçmişle sıradan bir sohbet satırı açar:
// ilk tur `cli_session_id`, hesap ve klasörü satırdan okuyup `--resume` yapar.
// Yalnız bu bilgisayarın gateway'i: dosya bu bilgisayarda.

export const CLAUDE_IMPORT_CAPABILITY = "chat.claude_import";
export const CLAUDE_IMPORT_PAGE = 30;
const LIST_TIMEOUT_MS = 20_000;
// 64 MiB'a kadar dosya kopyalanır ve ayrıştırılır; uzun sürebilir.
const IMPORT_TIMEOUT_MS = 120_000;
const FALLBACK_TITLE = t("Claude Code sohbeti");

// Meta bilinmiyorsa (eski gateway, ulaşılamadı) özellik YOK sayılır: yeni bir uç.
export function claudeImportAvailable(meta: GatewayMeta | null): boolean {
  return meta?.capabilities.includes(CLAUDE_IMPORT_CAPABILITY) === true;
}

export interface ClaudeSessionRow {
  id: string;
  title: string;
  workdir: string;
  workdir_ok: boolean;
  updated_at: string;
  size_bytes: number;
  too_large: boolean;
}

export interface ClaudeSessionsPage {
  sessions: ClaudeSessionRow[];
  next_cursor: string;
  truncated: boolean;
}

export interface ClaudeImportResult {
  cli_session_id: string;
  workdir: string;
  title: string;
  model: string;
  items: WireItem[];
  items_truncated: boolean;
  skipped_lines: number;
}

export function listClaudeSessions(options: { query?: string; cursor?: string; limit?: number } = {}): Promise<ClaudeSessionsPage> {
  const params = new URLSearchParams({ limit: String(options.limit ?? CLAUDE_IMPORT_PAGE) });
  const query = options.query?.trim();
  if (query) params.set("q", query);
  if (options.cursor) params.set("cursor", options.cursor);
  return apiJson<ClaudeSessionsPage>("gateway", "GET", `/v1/claude-sessions?${params}`, undefined, LIST_TIMEOUT_MS);
}

// Gateway bir istekte sınırlı sayıda dosya okur; aramada eşleşme olmayan bir sayfa boş ama imleçli gelir.
// Eşleşme çıkana ya da liste bitene dek ilerler; `active` false olunca (arama değişti) durur.
const MAX_EMPTY_PAGES = 40;
export async function findClaudeSessions(options: { query?: string; cursor?: string }, active: () => boolean): Promise<ClaudeSessionsPage> {
  let page = await listClaudeSessions(options);
  for (let i = 0; i < MAX_EMPTY_PAGES && page.sessions.length === 0 && page.next_cursor && active(); i += 1) {
    page = await listClaudeSessions({ ...options, cursor: page.next_cursor });
  }
  return page;
}

export function importClaudeSession(id: string, body: { account_id: string; workdir?: string }): Promise<ClaudeImportResult> {
  return apiJson<ClaudeImportResult>("gateway", "POST", `/v1/claude-sessions/${encodeURIComponent(id)}/import`, body, IMPORT_TIMEOUT_MS);
}

export function errorCode(error: unknown): string | null {
  if (!(error instanceof ApiError)) return null;
  try {
    const parsed: unknown = JSON.parse(error.body);
    const code = typeof parsed === "object" && parsed !== null ? (parsed as { code?: unknown }).code : undefined;
    return typeof code === "string" ? code : null;
  } catch { return null; }
}

export function isFolderProblem(error: unknown): boolean {
  const code = errorCode(error);
  return code === "workdir_required" || code === "workdir_invalid" || code === "workdir_outside_roots";
}

// Kullanıcıya gösterilen metin: sunucu cevabının kendisi değil, koddan türetilir
// (yol, kimlik ya da başlık ekrana ve loga sızmasın).
export function claudeImportErrorMessage(error: unknown, fallback: string): string {
  switch (errorCode(error)) {
    case "owner_only": return t("Bu işlem yalnız bu bilgisayarın sahibi için.");
    case "not_found": return t("Sohbet bulunamadı; terminalde silinmiş olabilir.");
    case "session_too_large": return t("Sohbet dosyası çok büyük (64 MB üstü); burada sürdürülemez.");
    case "account_invalid": return t("Seçilen hesap etkin bir Claude hesabı değil.");
    case "account_not_logged_in": return t("Bu hesapla bu bilgisayarda giriş yapılmamış.");
    case "workdir_required": return t("Sohbetin klasörü bilinmiyor; bir klasör seç.");
    case "workdir_invalid": return t("Klasör bulunamadı; başka bir klasör seç.");
    case "workdir_outside_roots": return t("Klasör izin verilen köklerin dışında; başka bir klasör seç.");
    case "workdir_too_long": return t("Klasör yolu Claude Code için fazla uzun; başka bir klasör seç.");
    case "workdir_unsupported_chars": return t("Klasör yolunda desteklenmeyen bir karakter var; başka bir klasör seç.");
    case "target_unsafe": return t("Hesabın proje klasörü bir bağ; güvenlik için yazılmadı.");
    case "session_empty": return t("Sohbet dosyasında henüz tamamlanmış satır yok.");
    case "invalid_id":
    case "invalid_body":
    case "invalid_cursor":
    case "invalid_limit":
    case "invalid_query":
    case "body_too_large":
    case "list_failed":
    case "import_failed":
      return fallback;
  }
  return error instanceof ApiError && error.status === 0 ? t("Amadeus servisine ulaşılamadı.") : fallback;
}

// İlk tur depodaki `repo_path`'i bu eşitlikle gönderir; yalnız tam eşleşen bir
// depo proje sayılır, yoksa klasör `adhoc_workdir` olur.
export function matchingProject(projects: readonly Project[], workdir: string): Project | undefined {
  const clean = (path: string) => path.length > 1 ? path.replace(/\/+$/, "") : path;
  return projects.find((project) => clean(project.repo_path) === clean(workdir));
}

// Seçilen Claude hesapları: etkin, kendi girişi olan (API anahtarı ya da yerel model değil).
export interface ClaudeAccountLike { id: string; brand: string; active: boolean; local?: boolean; auth?: string | null }
export function claudeImportAccounts<T extends ClaudeAccountLike>(accounts: readonly T[]): T[] {
  return accounts.filter((account) => account.brand === "claude" && account.active && !account.local
    && (!account.auth || account.auth === "subscription-cli"));
}

export interface ContinueInput {
  result: ClaudeImportResult;
  fallbackTitle: string;
  accountId: string;
  // Uygulamanın tanıdığı model; yoksa gönderilmez (satır modelsiz açılır).
  model?: string;
  projects: readonly Project[];
}

// Yeni sohbeti kurar: satır, sonra geçmiş. Geçmiş yazılamazsa satırı siler ve hatayı yeniden fırlatır
// (yarım sohbet kalmaz).
export async function createContinuedChat(input: ContinueInput): Promise<ChatSession> {
  const { result, accountId, model, projects } = input;
  const project = matchingProject(projects, result.workdir);
  const created = await apiJson<ChatSession>("backend", "POST", "/chat/sessions", {
    agent_id: null, brand: "claude", model: model ?? null, account_id: accountId, effort: null, fast: false,
    project_id: project?.id ?? null, adhoc_workdir: project ? null : result.workdir,
    cli_session_id: result.cli_session_id,
    title: result.title.trim() || input.fallbackTitle.trim() || FALLBACK_TITLE,
    parent_session_id: null,
  });
  try {
    await apiJson<unknown>("backend", "PUT", `/chat/sessions/${created.id}/messages`, result.items, 60_000);
  } catch (error) {
    try { await apiJson<unknown>("backend", "DELETE", `/chat/sessions/${created.id}`); }
    catch (cleanup) { console.warn("Yarım kalan sohbet silinemedi:", cleanup instanceof ApiError ? cleanup.status : t("ağ")); }
    throw error;
  }
  return created;
}
