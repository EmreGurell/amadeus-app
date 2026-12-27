import { t } from "./i18n.ts";
// Gateway uyumluluk kapısının saf mantığı (masaüstü ve mobil ortak).
// Sözleşme: docs/specs/11-gateway-uyumluluk-kapisi.md. Ağ çağrısı yok; istemci
// GET /v1/meta yanıtını (ya da 404/hata için null) buraya verir.

// Bu istemci derlemesinin konuştuğu API nesli. Gateway'deki APIVersion ile
// aynı sayı uzayı; yalnızca kırıcı değişiklikte artar.
export const CLIENT_API_VERSION = 1;

export interface GatewayMeta {
  apiVersion: number;
  minClientApi: number;
  capabilities: string[];
  gatewayVersion: string;
  // Gateway'in durum dizinine işletim sistemi erişimi kesilmişse true; alan yoksa false.
  storageBlocked: boolean;
}

// Gateway'in /v1/meta gövdesini (snake_case) doğrular; bozuksa null.
export function parseGatewayMeta(raw: unknown): GatewayMeta | null {
  if (!raw || typeof raw !== "object") return null;
  const body = raw as Record<string, unknown>;
  const { api_version: apiVersion, min_client_api: minClientApi, capabilities, gateway_version: gatewayVersion, storage_blocked: storageBlocked } = body;
  if (!Number.isInteger(apiVersion) || !Number.isInteger(minClientApi)) return null;
  if (!Array.isArray(capabilities) || !capabilities.every((item) => typeof item === "string")) return null;
  return {
    apiVersion: apiVersion as number,
    minClientApi: minClientApi as number,
    capabilities: capabilities as string[],
    gatewayVersion: typeof gatewayVersion === "string" ? gatewayVersion : "",
    storageBlocked: storageBlocked === true,
  };
}

export type GatewayCompat =
  | { level: "ok" }
  | { level: "warn"; reason: "unknown" | "optional_missing"; missing: string[] }
  | { level: "block"; reason: "client_too_old" | "required_missing"; missing: string[] };

export interface GatewayRequirements {
  clientApi?: number;
  required?: readonly string[];
  optional?: readonly string[];
}

// meta null = gateway /v1/meta vermedi (eski sürüm, 404) ya da yanıt okunamadı:
// bilinmiyor, ENGELLEMEZ, yalnız uyarır (geriye uyum).
export function evaluateGatewayCompat(meta: GatewayMeta | null, requirements: GatewayRequirements = {}): GatewayCompat {
  if (!meta) return { level: "warn", reason: "unknown", missing: [] };
  const clientApi = requirements.clientApi ?? CLIENT_API_VERSION;
  if (clientApi < meta.minClientApi) return { level: "block", reason: "client_too_old", missing: [] };
  const has = new Set(meta.capabilities);
  const requiredMissing = (requirements.required ?? []).filter((name) => !has.has(name));
  if (requiredMissing.length > 0) return { level: "block", reason: "required_missing", missing: requiredMissing };
  const optionalMissing = (requirements.optional ?? []).filter((name) => !has.has(name));
  if (optionalMissing.length > 0) return { level: "warn", reason: "optional_missing", missing: optionalMissing };
  return { level: "ok" };
}

// Özellik gizleme için: bilinmiyorsa (meta null) true döner, yani eski gateway'de
// özellik kapatılmaz (bugünkü davranış korunur).
export function gatewayHasCapability(meta: GatewayMeta | null, name: string): boolean {
  return meta ? meta.capabilities.includes(name) : true;
}

export function gatewayCompatMessage(compat: GatewayCompat): string | null {
  if (compat.level === "ok") return null;
  if (compat.level === "block") {
    return compat.reason === "client_too_old"
      ? t("Bu sürüm gateway ile uyumsuz: uygulama gateway'in desteklediği en eski sürümden daha eski. Uygulamayı güncelleyin.")
      : t("Bu sürüm gateway ile uyumsuz: gateway gerekli özellikleri sunmuyor ({missing}). Gateway'i güncelleyin.", { missing: compat.missing.join(", ") });
  }
  return compat.reason === "unknown"
    ? t("Gateway sürümü doğrulanamadı (eski bir sürüm olabilir). Bazı özellikler çalışmayabilir.")
    : t("Gateway bazı isteğe bağlı özellikleri sunmuyor ({missing}); ilgili özellikler kapatıldı.", { missing: compat.missing.join(", ") });
}
