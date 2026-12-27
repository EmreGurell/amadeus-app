// Names and logo ids for places that know only a brand id. Mirrors the desktop's fallback table
// (dashboard-v2/src/lib/provider-brands.ts BRANDS), whose ids and logo ids follow the built-in provider catalog
// (internal/providers/catalog.json). The five OpenAI-compatible ("api") brands have no mark drawn on the phone yet:
// ProviderLogo shows its neutral glyph for them, with the right name as the accessibility label.
const brands = {
 claude: { id: "claude", label: "Claude", logo_id: "claude" },
 codex: { id: "codex", label: "Codex", logo_id: "openai" },
 ollama: { id: "ollama", label: "Ollama", logo_id: "ollama" },
 openrouter: { id: "openrouter", label: "OpenRouter", logo_id: "openrouter" },
 deepseek: { id: "deepseek", label: "DeepSeek", logo_id: "deepseek" },
 moonshot: { id: "moonshot", label: "Kimi (Moonshot)", logo_id: "moonshot" },
 lmstudio: { id: "lmstudio", label: "LM Studio", logo_id: "lmstudio" },
 "openai-compat": { id: "openai-compat", label: "Özel (OpenAI uyumlu)", logo_id: "openai-compat" },
 copilot: { id: "copilot", label: "GitHub Copilot", logo_id: "githubcopilot" },
 grok: { id: "grok", label: "xAI / Grok", logo_id: "sparkles" },
 cursor: { id: "cursor", label: "Cursor", logo_id: "cursor" },
 antigravity: { id: "antigravity", label: "Antigravity", logo_id: "rocket" },
} as const;

export type ProviderBrand = (typeof brands)[keyof typeof brands];

export const UNKNOWN_PROVIDER_LABEL = 'Sağlayıcı bilgisi yok';

export function providerBrand(brand?: string | null): ProviderBrand | null {
  return brand && Object.hasOwn(brands, brand) ? brands[brand as keyof typeof brands] : null;
}

export function chatBrandLabel(brand?: string | null): string | null {
  return providerBrand(brand)?.label ?? null;
}
