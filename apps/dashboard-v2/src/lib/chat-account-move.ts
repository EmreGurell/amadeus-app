import { ApiError, apiJson, type ChatSession } from "@/lib/api";
import { errorCode } from "@/lib/claude-import";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { t } from "@amadeus/chat-core/i18n";

// Limite takılan bir Claude CLI sohbetini, geçmişiyle birlikte başka bir Claude hesabına taşıma (H8.5b).
// Gateway sohbetin oturum dosyasını yeni hesabın config dizinine kopyalar ve kaydı o hesaba bağlar
// (POST /v1/chat/account-move); kendiliğinden hiçbir şey taşınmaz. Uygulamanın satırı da (backend
// PATCH account_id) yeni hesaba geçer ki sıradaki tur onu göndersin. Yalnız bu bilgisayarın gateway'i: dosya bu bilgisayarda.

export const ACCOUNT_MOVE_CAPABILITY = "chat.account_move";
const TARGETS_TIMEOUT_MS = 10_000;
// 64 MiB'a kadar dosya kopyalanır.
const MOVE_TIMEOUT_MS = 120_000;
/** Hesabın etiketi bilinmiyorsa (liste henüz yüklenmedi ya da kimlik listede yok) gösterilen ad; kimlik asla gösterilmez. */
export const UNLABELED_ACCOUNT = t("Claude hesabı");

// Meta bilinmiyorsa (eski gateway, ulaşılamadı) özellik YOK sayılır: yeni bir uç.
export function accountMoveAvailable(meta: GatewayMeta | null): boolean {
  return meta?.capabilities.includes(ACCOUNT_MOVE_CAPABILITY) === true;
}

/** The chat can be moved: this Mac's, a Claude chat, saved with a real provider session. */
export function canOfferAccountMove(input: { remote: boolean; row: ChatSession | null; meta: GatewayMeta | null }): boolean {
  const { remote, row, meta } = input;
  if (remote || !row || row.brand !== "claude" || !accountMoveAvailable(meta)) return false;
  const cli = row.cli_session_id;
  return Boolean(cli) && !cli.startsWith("routine-result:") && !cli.startsWith("reserved:");
}

interface MoveTargets { account_id: string; targets: string[] }

export async function fetchMoveTargets(cliSessionId: string, fromAccountId?: string | null): Promise<string[]> {
  const params = new URLSearchParams({ cli_session_id: cliSessionId });
  if (fromAccountId) params.set("from_account_id", fromAccountId);
  const view = await apiJson<MoveTargets>("gateway", "GET", `/v1/chat/account-move?${params}`, undefined, TARGETS_TIMEOUT_MS);
  return Array.isArray(view?.targets) ? view.targets.filter((id): id is string => typeof id === "string") : [];
}

export function postAccountMove(cliSessionId: string, accountId: string, fromAccountId?: string | null): Promise<{ account_id: string }> {
  return apiJson<{ account_id: string }>("gateway", "POST", "/v1/chat/account-move", {
    cli_session_id: cliSessionId, account_id: accountId, ...(fromAccountId ? { from_account_id: fromAccountId } : {}),
  }, MOVE_TIMEOUT_MS);
}

export function patchSessionAccount(sessionId: number, accountId: string): Promise<ChatSession> {
  return apiJson<ChatSession>("backend", "PATCH", `/chat/sessions/${sessionId}`, { account_id: accountId });
}

// Kartta gösterilen metin koddan türetilir: sunucu cevabı (yol, kimlik) ekrana sızmasın.
export function accountMoveErrorMessage(error: unknown): string {
  switch (errorCode(error)) {
    case "owner_only": return t("Bu işlem yalnız bu bilgisayarın sahibi için.");
    case "chat_busy": return t("Sohbet şu an çalışıyor; bitince tekrar dene.");
    case "account_invalid": return t("Seçilen hesap etkin bir Claude hesabı değil.");
    case "account_not_logged_in": return t("Bu hesapla bu bilgisayarda giriş yapılmamış.");
    case "account_unavailable": return t("Seçilen hesap şu an uygun değil; başka bir hesap seç ya da sonra dene.");
    case "agent_pinned": return t("Bu sohbetin botu belirli bir hesaba bağlı; taşınamaz.");
    case "agent_unavailable": return t("Sohbetin botu bulunamadı ya da bu motorda taşınamaz.");
    case "chat_unsupported": return t("Bu sohbet başka hesaba taşınamaz.");
    case "workdir_required": return t("Sohbetin klasörü bilinmiyor; taşınamadı.");
    case "workdir_too_long": return t("Klasör yolu Claude Code için fazla uzun; taşınamadı.");
    case "workdir_unsupported_chars": return t("Klasör yolunda desteklenmeyen bir karakter var; taşınamadı.");
    case "session_file_missing": return t("Sohbetin oturum dosyası hesabın klasöründe yok; taşınamadı.");
    case "source_unsafe":
    case "target_unsafe": return t("Oturum dosyası ya da klasörü bir bağ; güvenlik için kopyalanmadı.");
    case "session_too_large": return t("Sohbet dosyası çok büyük (64 MB üstü); taşınamaz.");
    case "session_empty": return t("Sohbet dosyasında henüz tamamlanmış satır yok.");
  }
  return error instanceof ApiError && error.status === 0 ? t("Amadeus servisine ulaşılamadı.") : t("Sohbet başka hesaba taşınamadı; sohbet eski hesapta kaldı.");
}
