import { apiTargetOf } from "@/lib/session-ref";
import { apiJson } from "@/lib/api";
import { sendAutomationRunRequest } from "./automation-run-request";

export { sendAutomationRunRequest } from "./automation-run-request";

export interface ManualAutomationRunResponse {
  run: {
    outcome: "created" | "skipped" | "error";
    detail: Record<string, unknown> | null;
  };
  task: { id: number; status: string } | null;
}

export function runAutomationNow(ruleId: number, env = "local"): Promise<ManualAutomationRunResponse> {
  return sendAutomationRunRequest(ruleId, (path, key) =>
    apiJson<ManualAutomationRunResponse>("backend", "POST", path, undefined, undefined, key, apiTargetOf(env)),
  );
}
