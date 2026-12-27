import { ApiError } from "@/lib/api";
import { tServer } from "@amadeus/chat-core/i18n";

export function projectSourceError(reason: unknown, fallback: string): string {
  if (!(reason instanceof ApiError) || reason.status === 0 || !reason.body.trim()) return fallback;
  try {
    const body: unknown = JSON.parse(reason.body);
    if (typeof body === "string") return body || fallback;
    if (!body || typeof body !== "object") return fallback;
    const { message, error } = body as { message?: unknown; error?: unknown };
    if (typeof message === "string" && message.trim()) return message;
    if (Array.isArray(message)) {
      const messages = message.filter((item): item is string => typeof item === "string" && Boolean(item.trim()));
      return messages.join(" · ") || fallback;
    }
    return typeof error === "string" && error.trim() ? tServer(error) : fallback;
  } catch {
    return reason.body;
  }
}
