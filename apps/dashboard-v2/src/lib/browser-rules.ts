import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// What the person closed to the bots' browser (H9.1d-2): GET and PUT /v1/browser/rules.

export interface BrowserRules { blocked: string[]; offAgents: string[] }

export function parseBrowserRules(raw: unknown): BrowserRules {
  const value = raw as { blocked?: unknown; off_agents?: unknown } | null;
  if (typeof value !== "object" || value === null || !Array.isArray(value.blocked) || !Array.isArray(value.off_agents)) throw new Error(t("Tarayıcı kuralları okunamadı"));
  const texts = (list: unknown[]) => list.filter((one): one is string => typeof one === "string");
  return { blocked: texts(value.blocked), offAgents: texts(value.off_agents) };
}

export async function fetchBrowserRules(): Promise<BrowserRules> {
  return parseBrowserRules(await apiJson<unknown>("gateway", "GET", "/v1/browser/rules"));
}

export async function saveBrowserRule(change: { site: string; blocked: boolean } | { agent: string; allowed: boolean }): Promise<BrowserRules> {
  return parseBrowserRules(await apiJson<unknown>("gateway", "PUT", "/v1/browser/rules", change));
}
