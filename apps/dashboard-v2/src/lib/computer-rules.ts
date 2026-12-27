import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// What the person opened of this Mac to the bots (H9.1g): GET and PUT
// /v1/computer/rules, and the apps there are to choose from.

export type ComputerLevel = "view" | "control" | "blocked";
export interface ComputerApp { bundle: string; name: string }
export interface ComputerRules { apps: (ComputerApp & { level: ComputerLevel })[]; agents: string[]; problem: string }

const LEVELS: readonly unknown[] = ["view", "control", "blocked"];
const isApp = (value: unknown): value is ComputerApp => typeof value === "object" && value !== null
  && typeof (value as ComputerApp).bundle === "string" && typeof (value as ComputerApp).name === "string";

export function parseComputerRules(raw: unknown): ComputerRules {
  const value = raw as { apps?: unknown; agents?: unknown; problem?: unknown } | null;
  if (typeof value !== "object" || value === null || !Array.isArray(value.apps) || !Array.isArray(value.agents)) throw new Error(t("Bilgisayar kuralları okunamadı"));
  return {
    apps: value.apps.filter((app): app is ComputerRules["apps"][number] => isApp(app) && LEVELS.includes((app as { level?: unknown }).level)),
    agents: value.agents.filter((one): one is string => typeof one === "string"),
    problem: typeof value.problem === "string" ? value.problem : "",
  };
}

export async function fetchComputerRules(): Promise<ComputerRules> {
  return parseComputerRules(await apiJson<unknown>("gateway", "GET", "/v1/computer/rules"));
}

export async function fetchComputerApps(): Promise<ComputerApp[]> {
  const raw = await apiJson<{ apps?: unknown } | null>("gateway", "GET", "/v1/computer/apps");
  if (!Array.isArray(raw?.apps)) throw new Error(t("Uygulamalar okunamadı"));
  return raw.apps.filter(isApp);
}

export async function saveComputerRule(change: { app: string; level: ComputerLevel | "ask" } | { agent: string; allowed: boolean }): Promise<ComputerRules> {
  return parseComputerRules(await apiJson<unknown>("gateway", "PUT", "/v1/computer/rules", change));
}
