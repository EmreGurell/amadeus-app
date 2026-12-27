import { ApiError, apiJson } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export interface PairedDevice {
  id: string;
  name: string;
  platform: string;
  created_at: string;
  last_seen_at: string | null;
  revoked_at: string | null;
}

export interface DeviceEnrollment { code: string; expires_at: string }

// The backend's enrollment code lives 10 minutes; the countdown runs from when the code arrived
// so a server clock that differs from this Mac's cannot shorten or stretch it.
export const ENROLLMENT_TTL_MS = 10 * 60_000;

// `target` is the server whose devices these are; omitted, this Mac's own.
export const devicesApi = {
  // Revoked devices stay in the table for audit; the screen only shows live pairings.
  list: async (target?: string) => (await apiJson<PairedDevice[]>("backend", "GET", "/devices", undefined, undefined, undefined, target)).filter((device) => device.revoked_at === null),
  rename: (id: string, name: string, target?: string) => apiJson<PairedDevice>("backend", "PATCH", `/devices/${encodeURIComponent(id)}`, { name }, undefined, undefined, target),
  revoke: (id: string, target?: string) => apiJson<PairedDevice>("backend", "DELETE", `/devices/${encodeURIComponent(id)}`, undefined, undefined, undefined, target),
  // Where a phone reaches this Mac; null when it has no way in, or the backend is older than the question.
  phoneAddress: async () => (await apiJson<{ url: string | null }>("backend", "GET", "/devices/phone-address").catch(() => null))?.url ?? null,
  createEnrollment: (target?: string) => apiJson<DeviceEnrollment>("backend", "POST", "/devices/enrollments", undefined, undefined, undefined, target),
};

const PLATFORM_LABELS: Record<string, string> = { ios: "iOS", android: "Android", desktop: t("Masaüstü"), cli: "CLI", other: t("Diğer") };
export function platformLabel(platform: string): string {
  return PLATFORM_LABELS[platform] ?? platform;
}

export function lastSeenLabel(lastSeenAt: string | null, now = Date.now()): string {
  if (!lastSeenAt) return t("Henüz görülmedi");
  const time = Date.parse(lastSeenAt);
  if (Number.isNaN(time)) return t("Bilinmiyor");
  const minutes = Math.floor((now - time) / 60_000);
  if (minutes < 2) return t("Şimdi");
  if (minutes < 60) return t("{minutes} dk önce", { minutes });
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t("{hours} sa önce", { hours });
  return t("{hours} gün önce", { hours: Math.floor(hours / 24) });
}

export function countdownLabel(remainingMs: number): string {
  const seconds = Math.max(0, Math.ceil(remainingMs / 1000));
  return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
}

// Nest's error bodies are Turkish sentences ({"message": "..."}); anything else gets a generic line.
export function deviceErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    if (error.status === 403) return t("Bu işlem için Amadeus kullanıcı girişi gerekli. Eşleşmiş bir cihazla bu kod oluşturulamaz.");
    try {
      const message = (JSON.parse(error.body) as { message?: unknown }).message;
      if (typeof message === "string" && message.length < 200) return message;
    } catch { /* not JSON */ }
  }
  return fallback;
}
