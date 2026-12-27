import { evaluateGatewayCompat, type GatewayCompat, type GatewayMeta, type GatewayRequirements } from '@amadeus/chat-core';

// What the phone needs from the gateway. Without chat.stream nothing works;
// the rest only switches single features off (see docs/specs/11-gateway-uyumluluk-kapisi.md).
export const MOBILE_GATEWAY_REQUIREMENTS: GatewayRequirements = {
  required: ['chat.stream'],
  optional: ['attachments', 'vault.search', 'harness'],
};

export type GatewayCheck =
  | { status: 'reachable'; meta: GatewayMeta | null; compat: GatewayCompat }
  // Network failure or 5xx: no verdict on compatibility; other screens show the outage.
  | { status: 'unreachable' };

export async function checkGatewayCompat(
  fetchMeta: () => Promise<GatewayMeta | null>,
  requirements: GatewayRequirements = MOBILE_GATEWAY_REQUIREMENTS,
): Promise<GatewayCheck> {
  try {
    const meta = await fetchMeta();
    return { status: 'reachable', meta, compat: evaluateGatewayCompat(meta, requirements) };
  } catch {
    return { status: 'unreachable' };
  }
}
