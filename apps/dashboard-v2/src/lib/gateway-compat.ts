import { createContext, useContext } from "react";
import {
  evaluateGatewayCompat, parseGatewayMeta,
  type GatewayCompat, type GatewayMeta, type GatewayRequirements,
} from "@amadeus/chat-core/gateway-compat";
import { ApiError, apiJson } from "@/lib/api";

export * from "@amadeus/chat-core/gateway-compat";

// Masaüstünün gateway'den beklediği şey. required yoksa uygulama çalışmaz;
// optional yoksa yalnız ilgili özellik kapanır (bkz. docs/specs/11-gateway-uyumluluk-kapisi.md).
export const DESKTOP_GATEWAY_REQUIREMENTS: GatewayRequirements = {
  required: ["chat.stream"],
  optional: ["attachments", "vault.search", "rooms", "skills", "harness"],
};

export type GatewayCheck =
  | { status: "reachable"; meta: GatewayMeta | null; compat: GatewayCompat }
  // Gateway'e hiç ulaşılamadı (ağ/5xx): uyumluluk hakkında karar yok, başka
  // ekranlar bunu zaten gösterir.
  | { status: "unreachable" };

export async function checkGatewayCompat(requirements: GatewayRequirements = DESKTOP_GATEWAY_REQUIREMENTS): Promise<GatewayCheck> {
  try {
    const meta = parseGatewayMeta(await apiJson<unknown>("gateway", "GET", "/v1/meta"));
    return { status: "reachable", meta, compat: evaluateGatewayCompat(meta, requirements) };
  } catch (error) {
    const status = error instanceof ApiError ? error.status : 0;
    // 404/405 vb. 4xx: eski gateway, uç yok. Engelleme, uyar.
    if (status >= 400 && status < 500) {
      return { status: "reachable", meta: null, compat: evaluateGatewayCompat(null, requirements) };
    }
    return { status: "unreachable" };
  }
}

// Özellik gizleme için: meta bilinmiyorsa (eski gateway) özellik açık kalır.
export const GatewayMetaContext = createContext<GatewayMeta | null>(null);
export function useGatewayMeta(): GatewayMeta | null { return useContext(GatewayMetaContext); }
