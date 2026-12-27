import { t } from "@amadeus/chat-core/i18n";
export const MAX_CHAT_ATTACHMENTS = 10;
export const MAX_ATTACHMENT_BYTES = 20 * 1024 * 1024;

const imageExtensions = new Set([".png", ".jpg", ".jpeg", ".webp", ".gif"]);
const textExtensions = [
  ".md", ".txt", ".json", ".yaml", ".yml", ".toml", ".csv", ".go", ".ts", ".tsx", ".js",
  ".jsx", ".mjs", ".cjs", ".py", ".rs", ".swift", ".dart", ".java", ".kt", ".c", ".h", ".cc",
  ".cpp", ".hpp", ".sh", ".sql", ".html", ".htm", ".css", ".xml", ".svg", ".ini", ".conf",
  ".log", ".env", ".env.example", ".env.local", ".properties", ".gradle", ".makefile", ".dockerfile",
];
const namedTextFiles = new Set(["dockerfile", "makefile", ".env", ".env.example", ".env.local"]);

export function classifyAttachmentName(name) {
  const base = name.split(/[\\/]/).at(-1)?.toLowerCase() ?? "";
  if (namedTextFiles.has(base)) return "text";
  if (imageExtensions.has(longestSuffix(base, [...imageExtensions]))) return "image";
  if (longestSuffix(base, textExtensions)) return "text";
  if (base.endsWith(".pdf")) return "pdf";
  return null;
}

function longestSuffix(name, suffixes) {
  return suffixes.filter((suffix) => name.endsWith(suffix)).sort((left, right) => right.length - left.length)[0] ?? null;
}

export function preflightAttachmentFiles(files, currentCount) {
  const accepted = [];
  const rejected = [];
  let count = currentCount;
  for (const file of files) {
    const kind = classifyAttachmentName(file.name);
    const reason = count >= MAX_CHAT_ATTACHMENTS ? t("Bir mesaj en fazla 10 dosya içerebilir.")
      : file.size > MAX_ATTACHMENT_BYTES ? t("Dosya 20 MB sınırını aşıyor.")
        : !kind ? t("Bu dosya türü desteklenmiyor.") : null;
    if (reason) rejected.push({ name: file.name, reason });
    else {
      accepted.push({ file, kind });
      count += 1;
    }
  }
  return { accepted, rejected };
}

export function createUploadingAttachment(id, fileName, kind, size) {
  return { id, fileName, kind, size, status: "uploading" };
}

export function createReadyAttachment(id, metadata) {
  return { id, fileName: metadata.name, kind: metadata.kind, size: metadata.size, status: "ready", metadata };
}

export function forkAttachmentsForComposer(attachments, newId = () => crypto.randomUUID()) {
  return attachments.map((metadata) => createReadyAttachment(newId(), metadata));
}

export function retryMessagePayload(user) {
  return { prompt: user?.text?.trim() ?? "", attachments: user?.attachments ?? [] };
}

export function transcriptAttachmentIds(items) {
  return new Set(items.flatMap((item) => (item.attachments ?? []).map((attachment) => attachment.id)));
}

export function unreferencedAttachmentIds(attachments, referencedIds) {
  return [...new Set(attachments.map((attachment) => attachment.id))]
    .filter((id) => !referencedIds.has(id));
}

export function attachmentReducer(items, action) {
  if (action.type === "add") return [...items, action.item];
  if (action.type === "ready") return items.map((item) => item.id === action.id && item.status === "uploading"
    ? { ...item, status: "ready", metadata: action.metadata, previewUrl: undefined } : item);
  if (action.type === "error") return items.map((item) => item.id === action.id && item.status === "uploading"
    ? { ...item, status: "error", error: action.message } : item);
  if (action.type === "restore") return [...action.items, ...items.filter((item) =>
    !action.items.some((restored) => restored.id === item.id))];
  if (action.type === "remove") return items.filter((item) => item.id !== action.id);
  if (action.type === "clear") return [];
  return items;
}

export function canSubmitAttachments(items, capabilities) {
  if (items.some((item) => item.status !== "ready" || !item.metadata)) return false;
  if (items.length === 0) return true;
  if (!capabilities) return false;
  return items.every((item) => capabilities[item.kind] === true);
}

export function unsupportedAttachmentMessage(kind, model, reason) {
  const action = kind === "image" ? t("Görsel destekleyen bir model seç ya da görseli kaldır.")
    : kind === "pdf" ? t("PDF dosyasını kaldır ya da destekleyen bir model seç.") : t("Metin dosyasını kaldır ya da destekleyen bir model seç.");
  const what = kind === "image" ? t("Bu model görselleri okuyamıyor ({model}).", { model })
    : kind === "pdf" ? t("Bu model PDF dosyalarını okuyamıyor ({model}).", { model }) : t("Bu model metin dosyalarını okuyamıyor ({model}).", { model });
  return `${what} ${action}${reason ? ` ${reason}` : ""}`;
}

export function queuedMessage(text, items = []) {
  return {
    text,
    attachments: items.filter((item) => item.status === "ready" && item.metadata)
      .map((item) => ({ ...item.metadata })),
  };
}

export function formatAttachmentSize(size) {
  if (size < 1024 * 1024) return `${size === 0 ? 0 : Math.max(1, Math.round(size / 1024))} KB`;
  return `${(size / (1024 * 1024)).toLocaleString("tr-TR", { maximumFractionDigits: 1 })} MB`;
}
