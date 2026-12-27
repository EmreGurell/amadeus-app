import { t } from "@amadeus/chat-core/i18n";
export function memoryErrorMessage(error: unknown): string {
  if (error instanceof Error && error.message) {
    try {
      const body = JSON.parse(error.message) as { message?: unknown; error?: unknown };
      if (typeof body.message === "string" && body.message) return body.message;
      if (typeof body.error === "string" && body.error) return body.error;
    } catch {
      return error.message;
    }
    return error.message;
  }
  return t("İşlem başarısız oldu.");
}
