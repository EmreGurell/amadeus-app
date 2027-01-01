import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export type MemoryReviewResult = "ok" | "empty" | "limit" | "error" | "no_source";
export type MemoryReviewAction = "add" | "replace" | "remove" | "merge" | "move";

export interface MemoryReviewChange {
  id: string;
  at: string;
  scope: "shared" | "project" | "agent";
  file: "MEMORY" | "USER" | "ARCHIVE";
  action: MemoryReviewAction;
  old_text?: string;
  new_text?: string;
  status: "applied" | "undone";
}

// The gateway's /v1/harness/memory-review view: the switch, the last review and the recent edits.
export interface MemoryReviewView {
  enabled: boolean;
  last: { at: string; result: MemoryReviewResult; applied: number } | null;
  changes: MemoryReviewChange[];
  // Missing on a gateway older than H4.2d.
  suggestions?: SkillSuggestion[];
}

// Work the person asked for in several chats or on several days.
export interface SkillSuggestion {
  id: string;
  title: string;
  steps: string;
  times: number;
  last_at: string;
}

const PATH = "/v1/harness/memory-review";

export function fetchMemoryReview(): Promise<MemoryReviewView> {
  return apiJson<MemoryReviewView>("gateway", "GET", PATH);
}

export function saveMemoryReviewEnabled(enabled: boolean): Promise<MemoryReviewView> {
  return apiJson<MemoryReviewView>("gateway", "PUT", PATH, { enabled });
}

export function undoMemoryReviewChange(id: string): Promise<MemoryReviewView> {
  return apiJson<MemoryReviewView>("gateway", "POST", `${PATH}/changes/${encodeURIComponent(id)}/undo`);
}

export function answerSkillSuggestion(id: string, answer: "dismiss" | "done"): Promise<MemoryReviewView> {
  return apiJson<MemoryReviewView>("gateway", "POST", `${PATH}/suggestions/${encodeURIComponent(id)}/${answer}`);
}

// The gateway's refusals (404/409) carry one plain sentence in {"error": "..."}; anything else gets the fallback.
export function memoryReviewErrorText(error: unknown, fallback: string): string {
  const failure = error as { status?: number; body?: string };
  if ((failure.status === 404 || failure.status === 409) && typeof failure.body === "string") {
    try {
      const message = (JSON.parse(failure.body) as { error?: unknown }).error;
      if (typeof message === "string" && message.trim()) return message.trim();
    } catch { /* fall through to the fallback */ }
  }
  return fallback;
}

export function memoryReviewLayerName(scope: MemoryReviewChange["scope"], file: MemoryReviewChange["file"]): string {
  if (file === "ARCHIVE") return t("Uzun süreli bellek");
  if (scope === "project") return t("Proje belleği");
  if (scope === "agent") return t("Bot belleği");
  return file === "USER" ? t("Kullanıcı bilgisi") : t("Ortak bellek");
}

export function memoryReviewStatusText(last: MemoryReviewView["last"]): string | null {
  if (!last) return null;
  switch (last.result) {
    case "ok": return last.applied > 0 ? t("Son inceleme: {applied} değişiklik yazıldı", { applied: last.applied }) : t("Son inceleme: yazılacak bir şey bulunmadı");
    case "empty": return t("Son inceleme: yazılacak bir şey bulunmadı");
    case "limit": return t("Limit azaldığı için bekliyor");
    case "no_source": return t("Son inceleme: sohbet metni okunamadı");
    default: return t("Son inceleme tamamlanamadı");
  }
}
