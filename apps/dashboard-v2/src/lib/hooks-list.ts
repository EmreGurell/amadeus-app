import { apiJson } from "@/lib/api";

// The user's hooks, as the gateway's GET /v1/harness/hooks reports them.
export interface ListedHook {
  name: string;
  event: "PreToolUse" | "PostToolUse" | "Stop";
  matcher: string;
  command: string;
  timeout_seconds: number;
  on_failure: "block" | "";
}

export interface HooksList {
  path: string;
  exists: boolean;
  error: string;
  hooks: ListedHook[];
  invalid: string[];
  unsupported: string[];
}

export function fetchHooksList(): Promise<HooksList> {
  return apiJson<HooksList>("gateway", "GET", "/v1/harness/hooks");
}
