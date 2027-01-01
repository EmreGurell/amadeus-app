import { apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export type SandboxMode = "off" | "auto" | "strict";
export type SandboxNetwork = "open" | "sites";
export type SandboxChange = { mode: SandboxMode } | { network: SandboxNetwork } | { site: string; allowed: boolean };

// The Bash cage's setting, as the gateway's /v1/harness/sandbox reports it.
// unavailable_reason is plain Turkish, written by the gateway.
export interface SandboxSetting {
  mode: SandboxMode;
  available: boolean;
  unavailable_reason?: string;
  platform: string;
  keychain: "deny" | "allow";
  source: "default" | "flag" | "setting";
  /** What the commands reach on the internet; absent on a gateway that cannot limit it. */
  network?: SandboxNetwork;
  /** The person's own sites, on top of default_sites. */
  sites?: string[];
  default_sites?: string[];
}

export function fetchSandboxSetting(): Promise<SandboxSetting> {
  return apiJson<SandboxSetting>("gateway", "GET", "/v1/harness/sandbox");
}

export function saveSandboxSetting(change: SandboxChange): Promise<SandboxSetting> {
  return apiJson<SandboxSetting>("gateway", "PUT", "/v1/harness/sandbox", change);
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
