import { t, tServer } from "@amadeus/chat-core/i18n";
const UPLOAD_INTERRUPTED_MESSAGE = t("Yükleme yarıda kesildi, yeniden ekle");
const RFC5987_ATTR_CHAR = /^[A-Za-z0-9!#$&+.^_`|~-]$/;
const ATTACHMENT_UPLOAD_ERROR_KINDS = new Set(["connect", "timeout", "http", "local"]);

export class AttachmentUploadError extends Error {
  constructor(kind, message, status) {
    super(message);
    this.name = "AttachmentUploadError";
    this.kind = kind;
    if (Number.isInteger(status)) this.status = status;
  }
}

export function attachmentContentDisposition(fileName) {
  let encoded = "";
  for (const byte of new TextEncoder().encode(fileName)) {
    const character = String.fromCharCode(byte);
    encoded += RFC5987_ATTR_CHAR.test(character)
      ? character
      : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
  }
  return `attachment; filename*=UTF-8''${encoded}`;
}

function payloadFrom(error) {
  if (error && typeof error === "object") {
    if (ATTACHMENT_UPLOAD_ERROR_KINDS.has(error.kind)) return error;
    if (typeof error.message === "string") {
      try {
        const parsed = JSON.parse(error.message);
        if (parsed && typeof parsed === "object") return parsed;
      } catch {
        return error;
      }
    }
    return error;
  }
  if (typeof error !== "string") return null;
  try {
    const parsed = JSON.parse(error);
    return parsed && typeof parsed === "object" ? parsed : null;
  } catch {
    return null;
  }
}

export function normalizeAttachmentUploadError(error) {
  if (error instanceof AttachmentUploadError) return error;
  const payload = payloadFrom(error);
  const kind = ATTACHMENT_UPLOAD_ERROR_KINDS.has(payload?.kind) ? payload.kind : "local";
  const status = Number.isInteger(payload?.status) ? payload.status : undefined;
  const rawMessage = typeof payload?.message === "string"
    ? payload.message
    : error instanceof Error ? error.message : typeof error === "string" ? tServer(error) : t("Yükleme başarısız oldu.");
  const message = kind === "timeout" || (kind === "http" && status === undefined)
    ? UPLOAD_INTERRUPTED_MESSAGE
    : rawMessage;
  return new AttachmentUploadError(kind, message, status);
}

export function shouldRetryAttachmentUpload(error) {
  return error instanceof AttachmentUploadError && error.kind === "connect";
}
