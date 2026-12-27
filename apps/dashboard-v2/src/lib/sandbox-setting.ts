import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export type SandboxMode = "off" | "auto" | "strict";

// The Bash cage's setting, as the gateway's /v1/harness/sandbox reports it.
// unavailable_reason is plain Turkish, written by the gateway.
export interface SandboxSetting {
  mode: SandboxMode;
  available: boolean;
  unavailable_reason?: string;
  platform: string;
  keychain: "deny" | "allow";
  source: "default" | "flag" | "setting";
}

export function fetchSandboxSetting(): Promise<SandboxSetting> {
  return apiJson<SandboxSetting>("gateway", "GET", "/v1/harness/sandbox");
}

export function saveSandboxMode(mode: SandboxMode): Promise<SandboxSetting> {
  return apiJson<SandboxSetting>("gateway", "PUT", "/v1/harness/sandbox", { mode });
}

// The gateway's refusal (409) carries one plain sentence in {"error": "..."}; anything else gets a generic line.
export function sandboxSaveErrorText(error: unknown): string {
  const failure = error as { status?: number; body?: string };
  if (failure.status === 409 && typeof failure.body === "string") {
    try {
      const message = (JSON.parse(failure.body) as { error?: unknown }).error;
      if (typeof message === "string" && message.trim()) return message.trim();
    } catch { /* fall through to the generic line */ }
  }
  return t("Kaydedilemedi, tekrar dene.");
}
