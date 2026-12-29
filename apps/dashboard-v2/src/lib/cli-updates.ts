import { apiJson } from "@/lib/api";

export type CliUpdateState = "up_to_date" | "waiting" | "busy" | "unmanaged" | "error" | "unknown";

// One managed CLI, as the gateway's /v1/cli-updates reports it. Times are RFC3339; empty fields are absent.
export interface CliToolStatus {
  tool: string;
  package: string;
  managed: boolean;
  // Not updated by itself; the maker's installer can renew it when asked.
  can_install?: boolean;
  installed_version?: string;
  latest_version?: string;
  state: CliUpdateState;
  reason?: string;
  checked_at?: string;
  updated_at?: string;
  updated_from?: string;
}

export interface CliUpdatesResponse {
  enabled: boolean;
  tools: CliToolStatus[];
}

// A check may run an npm install, which the gateway gives up on after five minutes.
const CHECK_TIMEOUT_MS = 6 * 60 * 1000;

export function fetchCliUpdates(): Promise<CliUpdatesResponse> {
  return apiJson<CliUpdatesResponse>("gateway", "GET", "/v1/cli-updates");
}

export function checkCliUpdates(): Promise<CliUpdatesResponse> {
  return apiJson<CliUpdatesResponse>("gateway", "POST", "/v1/cli-updates/check", undefined, CHECK_TIMEOUT_MS);
}

export function installCliTool(tool: string): Promise<CliUpdatesResponse> {
  return apiJson<CliUpdatesResponse>("gateway", "POST", "/v1/cli-updates/install", { tool }, CHECK_TIMEOUT_MS);
}

// A tool's brand is its command name (codex, claude).
export const cliToolLabels: Record<string, string> = { codex: "Codex CLI", claude: "Claude Code" };
