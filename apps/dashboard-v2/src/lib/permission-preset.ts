import { apiJson, type ApprovalMode, type PermissionPreset } from "@/lib/api";
import { apiTargetOf, bodylessTargetTail, targetTail } from "@/lib/session-ref";

// The gateway's permission preset of a chat (H5.1f). The gateway owns plan mode now: the chat's plan state is read
// from it and written to it. A gateway from before H5.1f does not know these endpoints (404/405): reading then
// gives no answer and writing falls back to the approval-mode endpoint, so such a gateway works as it did.

const APPROVAL_MODES: readonly string[] = ["ask", "auto_risky", "full_auto"];
const isApprovalMode = (value: unknown): value is ApprovalMode => typeof value === "string" && APPROVAL_MODES.includes(value);

export interface ChatPresetState {
  // "" = the gateway has no stored mode: the client shows its own default.
  preset: PermissionPreset | "";
  // The mode under plan mode too; null when the gateway did not say.
  approvalMode: ApprovalMode | null;
  planMode: boolean;
}

export function endpointMissing(error: unknown): boolean {
  const status = (error as { status?: unknown } | null)?.status;
  return status === 404 || status === 405;
}

// Gateways (by target; "" = this Mac) that answered 404/405 to the preset endpoint, with when they did. For five
// minutes they are not asked again: reads give no answer and writes go straight to the approval-mode endpoint. Then
// the new endpoint is tried once more: an answer clears the mark, another 404/405 renews it. So a passing 404 (a
// proxy, a gateway restarting) does not turn the endpoint off for the whole app session.
export const OLD_GATEWAY_RETRY_MS = 5 * 60_000;
const oldGateways = new Map<string, number>();
const gatewayKey = (env?: string): string => apiTargetOf(env) ?? "";
let clock: () => number = () => Date.now();

const isOldGateway = (key: string): boolean => {
  const markedAt = oldGateways.get(key);
  return markedAt !== undefined && clock() - markedAt < OLD_GATEWAY_RETRY_MS;
};
const markOldGateway = (key: string) => { oldGateways.set(key, clock()); };

export function resetPresetEndpointMemory(): void { oldGateways.clear(); }
/** For tests: the clock the old-gateway mark is timed by (none = the real one). */
export function setPresetEndpointClock(next?: () => number): void { clock = next ?? (() => Date.now()); }

export function parseChatPermissionPreset(raw: unknown): ChatPresetState | null {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return null;
  const body = raw as Record<string, unknown>;
  const approvalMode = isApprovalMode(body.approval_mode) ? body.approval_mode : null;
  if (body.plan_mode === true) return { preset: "plan", approvalMode: approvalMode ?? (isApprovalMode(body.preset) ? body.preset : null), planMode: true };
  if (body.preset === "") return { preset: "", approvalMode, planMode: false };
  if (isApprovalMode(body.preset)) return { preset: body.preset, approvalMode: approvalMode ?? body.preset, planMode: false };
  return null;
}

// null: the gateway does not know the endpoint, or its answer is not one this client reads. Other failures throw.
export async function readChatPermissionPreset(ids: { sessionId?: string | null; cliSessionId?: string | null },
  env?: string): Promise<ChatPresetState | null> {
  const key = gatewayKey(env);
  if (isOldGateway(key)) return null;
  const query = ids.sessionId ? `session_id=${encodeURIComponent(ids.sessionId)}`
    : `cli_session_id=${encodeURIComponent(ids.cliSessionId ?? "")}`;
  let raw: unknown;
  try {
    raw = await apiJson<unknown>("gateway", "GET", `/v1/chat/permission-preset?${query}`, ...bodylessTargetTail(env));
  } catch (error) {
    if (endpointMissing(error)) { markOldGateway(key); return null; }
    throw error;
  }
  oldGateways.delete(key);
  return parseChatPermissionPreset(raw);
}

// The live write of a chosen preset to the chat's gateway session.
export async function writeLiveChatPreset(sessionId: string, preset: PermissionPreset, env?: string): Promise<void> {
  const key = gatewayKey(env);
  if (!isOldGateway(key)) {
    try {
      await apiJson("gateway", "POST", "/v1/chat/permission-preset", { session_id: sessionId, preset }, ...targetTail(env));
      oldGateways.delete(key);
      return;
    } catch (error) {
      if (!endpointMissing(error)) throw error;
      markOldGateway(key);
    }
  }
  // An older gateway: its plan mode is only the turn's own plan_mode flag, so there is nothing to write for plan.
  if (preset === "plan") return;
  await apiJson("gateway", "POST", "/v1/chat/approval-mode", { session_id: sessionId, mode: preset }, ...targetTail(env));
}
