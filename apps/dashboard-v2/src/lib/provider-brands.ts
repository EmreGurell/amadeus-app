import type { Provider } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

type ProviderBrand = Pick<Provider, "id" | "label" | "logo_id">;

// Names and marks for places that have only a brand id and no loaded catalog. Provider IDs and logo IDs follow the
// built-in provider catalog, not model names (sidebar-chat-brand.test.tsx holds them to it).
const BRANDS: Record<string, ProviderBrand> = {
  claude: { id: "claude", label: t("Claude"), logo_id: "claude" },
  codex: { id: "codex", label: t("Codex"), logo_id: "openai" },
  ollama: { id: "ollama", label: t("Ollama"), logo_id: "ollama" },
  openrouter: { id: "openrouter", label: t("OpenRouter"), logo_id: "openrouter" },
  deepseek: { id: "deepseek", label: t("DeepSeek"), logo_id: "deepseek" },
  moonshot: { id: "moonshot", label: t("Kimi (Moonshot)"), logo_id: "moonshot" },
  lmstudio: { id: "lmstudio", label: t("LM Studio"), logo_id: "lmstudio" },
  "openai-compat": { id: "openai-compat", label: t("Özel (OpenAI uyumlu)"), logo_id: "openai-compat" },
  copilot: { id: "copilot", label: t("GitHub Copilot"), logo_id: "githubcopilot" },
  grok: { id: "grok", label: "xAI / Grok", logo_id: "sparkles" },
  cursor: { id: "cursor", label: t("Cursor"), logo_id: "cursor" },
  antigravity: { id: "antigravity", label: t("Antigravity"), logo_id: "rocket" },
};

// The subscription CLIs whose chats run on Amadeus's tools through the gateway's bridge (accounts.BridgeCLIBrand).
export function isBridgeCliBrand(brand: string | null | undefined): boolean {
  return brand === "claude" || brand === "codex" || brand === "antigravity";
}

export function providerBrand(brand?: string | null): ProviderBrand | undefined {
  return brand && Object.hasOwn(BRANDS, brand) ? BRANDS[brand] : undefined;
}

// A brand with no CLI at all (catalog kind "api"): its accounts run only on the native engine, so an agent's CLI or
// Bridge engine cannot use it. Its agents' main chat turns run on the gateway's native loop (H3.1f), which takes text
// attachments (H3.6a), images the model can see (H3.6b), PDFs when the agent has file access and the gateway's host
// has poppler (H3.6e), mid-turn messages and compaction (H3.6c) and plan mode (H3.6g).
export function isNativeOnlyBrand(brand: string | null | undefined, providers: readonly Provider[]): boolean {
  return providers.some((provider) => provider.id === brand && provider.kind === "api");
}

export const NATIVE_ONLY_USES = t("ana sohbette, grup sohbetinde, yardımcı bot olarak ve görevlerde");
// What the main chat of such an agent depends on. Attachment kinds are not named as present or missing here: the
// composer takes them, with the reason for a missing one (poppler, file access, the model's image support), from the
// gateway's answer for that agent and model (GET /v1/chat/attachment-capabilities, internal/httpapi).
export const NATIVE_CHAT_LIMITS = t("Ekleyebileceğin dosya türleri, sıkıştırma ve efor seçimi modele göre değişir.");

// A chat with a local model runs on the gateway's native loop too, whether an agent or the model itself is chosen
// (H3.6o); not an agent set to the CLI engine.
export function runsOnNativeLoop(brand: string | null | undefined, providers: readonly Provider[]): boolean {
  return brand === "ollama" || isNativeOnlyBrand(brand, providers);
}

// Whether a chat with this target offers Plan mode: Claude's (its CLI's own plan mode) and, since H3.6g, an agent of
// a native-only brand (the gateway's native plan mode). A native-only brand chosen without an agent has no main chat.
export function chatPlanAvailable(target: { kind: "brand"; brand: string } | { kind: "agent"; agent: { brand: string; engine?: string | null } } | null | undefined,
  providers: readonly Provider[]): boolean {
  if (!target) return false;
  if (target.kind === "brand") return target.brand === "claude" || target.brand === "ollama";
  if (target.agent.brand === "ollama") return target.agent.engine !== "cli";
  return target.agent.brand === "claude" || isNativeOnlyBrand(target.agent.brand, providers);
}
