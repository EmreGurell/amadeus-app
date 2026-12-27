import { oneLine } from "@amadeus/chat-core/plain-text";
import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// The logins the bot's browser remembers (H9.1d): GET, PUT and DELETE /v1/browser/logins. Never their contents.

// Chats without a bot of the person's, by the engine they run on.
export const PLAIN_CHATS: readonly { id: string; name: string }[] = [{ id: "brand:claude", name: t("Claude (botsuz sohbet)") }, { id: "brand:codex", name: t("Codex (botsuz sohbet)") }, { id: "brand:antigravity", name: t("Antigravity (botsuz sohbet)") }];

export interface BrowserLogin { site: string; ask: boolean; agents: string[]; savedAt: string; usedAt: string | null }

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null && !Array.isArray(value);

export function parseBrowserLogins(raw: unknown): BrowserLogin[] {
  if (!isRecord(raw) || !Array.isArray(raw.logins)) throw new Error(t("Kayıtlı girişler okunamadı"));
  return raw.logins.filter(isRecord).filter((one) => typeof one.site === "string" && one.site !== "").map((one) => ({
    site: one.site as string, ask: one.ask !== false,
    agents: Array.isArray(one.agents) ? one.agents.filter((id): id is string => typeof id === "string") : [],
    savedAt: typeof one.saved_at === "string" ? one.saved_at : "", usedAt: typeof one.used_at === "string" ? one.used_at : null,
  }));
}

export async function fetchBrowserLogins(): Promise<BrowserLogin[]> {
  return parseBrowserLogins(await apiJson<unknown>("gateway", "GET", "/v1/browser/logins"));
}

export async function saveBrowserLogin(site: string, change: { ask: boolean } | { agent: string; allowed: boolean }): Promise<BrowserLogin[]> {
  return parseBrowserLogins(await apiJson<unknown>("gateway", "PUT", "/v1/browser/logins", { site, ...change }));
}

// null: all of them.
export async function forgetBrowserLogin(site: string | null): Promise<BrowserLogin[]> {
  return parseBrowserLogins(await apiJson<unknown>("gateway", "DELETE", `/v1/browser/logins?${site === null ? "all=1" : `site=${encodeURIComponent(site)}`}`));
}

// The gateway's own sentence, or a plain one.
export function browserLoginsErrorText(error: unknown, otherwise: string): string {
  const body = (error as { body?: unknown } | null)?.body;
  if (typeof body === "string") {
    try {
      const reason = (JSON.parse(body) as { error?: unknown } | null)?.error;
      if (typeof reason === "string" && reason.trim()) return oneLine(reason, 200);
    } catch { /* not the gateway's JSON */ }
  }
  return otherwise;
}
