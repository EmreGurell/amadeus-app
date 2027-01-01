import { ApiError, apiJson } from "@/lib/api";
import { bodylessTargetTail, targetTail } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

export type PushChannel = "telegram" | "apns";

// What the backend says about a channel. No secret ever comes back: not the bot token, the chat number or the key.
export type TelegramStatus =
  | { configured: false }
  | { configured: true; chat_label: string; broken?: undefined }
  | { configured: true; broken: true; reason: string };

export type ApnsStatus =
  | { configured: false; source: null; devices: number }
  | { configured: true; source: "settings" | "env"; devices: number; broken?: undefined; reason?: undefined }
  | { configured: true; source: "settings" | "env"; devices: number; broken: true; reason: string };

export interface TelegramInput { bot_token: string; chat_id: string }
export interface ApnsInput { key_p8: string; key_id: string; team_id: string }

export interface TestResult { ok: boolean; sent?: number; reason?: string }

const PATH: Record<PushChannel, string> = { telegram: "/push/telegram", apns: "/push/apns" };

// `env`: whose notifications these are, this computer's ("local") or a server's (its id).
export function fetchChannel<T>(channel: PushChannel, env?: string): Promise<T> {
  return apiJson<T>("backend", "GET", PATH[channel], ...bodylessTargetTail(env));
}

export function saveChannel<T>(channel: PushChannel, body: TelegramInput | ApnsInput, env?: string): Promise<T> {
  return apiJson<T>("backend", "PUT", PATH[channel], body, ...targetTail(env));
}

export function removeChannel(channel: PushChannel, env?: string): Promise<{ ok: true }> {
  return apiJson<{ ok: true }>("backend", "DELETE", PATH[channel], ...bodylessTargetTail(env));
}

export function testChannel(channel: PushChannel, env?: string): Promise<TestResult> {
  return apiJson<TestResult>("backend", "POST", `${PATH[channel]}/test`, ...bodylessTargetTail(env));
}

// Nest's error bodies carry a Turkish sentence; the request body (the secret) is never echoed into a message.
export function phoneErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    if (error.status === 403) return t("Bu işlem için Amadeus kullanıcı girişi gerekli.");
    try {
      const message = (JSON.parse(error.body) as { message?: unknown }).message;
      if (typeof message === "string" && message.length < 240) return message;
    } catch { /* not JSON */ }
  }
  return fallback;
}

export function isMissingEndpoint(error: unknown): boolean {
  return error instanceof ApiError && error.status === 404;
}

export function testResultText(channel: PushChannel, result: TestResult): string {
  if (!result.ok) return result.reason || t("Deneme bildirimi gönderilemedi.");
  if (channel === "telegram") return t("Deneme bildirimi gönderildi.");
  const count = result.sent ?? 1;
  return count === 1 ? t("Deneme bildirimi telefona gönderildi.") : t("Deneme bildirimi {count} telefona gönderildi.", { count });
}
