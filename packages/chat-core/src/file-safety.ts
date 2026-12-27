import { t } from "./i18n.ts";
// What a client may do with a file the model sent (H7.3c-2). Its name and its content are both the model's.
import { oneLine } from "./plain-text.ts";

// The only types a client opens directly: ones whose viewer shows them without running them.
const IMAGE_EXTENSIONS = new Set(["png", "jpg", "jpeg", "webp", "gif"]);
const AUDIO_EXTENSIONS = new Set(["mp3", "m4a", "wav", "aac", "flac", "ogg", "opus"]);
const VIDEO_EXTENSIONS = new Set(["mp4", "m4v", "mov", "webm"]);
const TEXT_EXTENSIONS = new Set(["txt", "md", "markdown", "csv", "tsv", "log", "json", "jsonl", "yaml", "yml", "toml", "ini", "conf",
  "diff", "patch"]);
// Types the system or a browser would run a script from when they are opened from the disk, where the gateway's sandbox
// header (internal/httpapi/attachments_http.go) does not reach. One anywhere in a name keeps the file from being opened.
const ACTIVE_EXTENSIONS = new Set(["html", "htm", "xhtml", "xht", "svg", "svgz", "xml", "xsl", "xslt", "js", "mjs", "command", "sh", "app",
  "scpt", "jar", "py", "rb", "pl", "php", "bat", "cmd", "ps1", "vbs", "webloc", "url", "terminal", "workflow", "action"]);
const ACTIVE_TYPES = new Set(["text/html", "text/xml", "application/xml"]);
const PREVIEW_TYPES = new Set(["image/png", "image/jpeg", "image/jpg", "image/webp", "image/gif"]);

// The name a file is shown, opened and saved under: one line without invisible characters, the last part of a path and
// no "..". A leading dot stays.
export function safeFileName(value: unknown): string {
  const parts = oneLine(value).split(/[/\\]/).map((part) => part.replace(/\.{2,}/g, ".").trim()).filter((part) => /[^. ]/.test(part));
  return parts.at(-1) ?? t("dosya");
}

// Whether opening the file could run a script. The gateway stores every text file as text/plain, so the name decides as
// much as the type: any of its extensions, and .html or .svg anywhere in it.
export function isActiveContent(name: unknown, mime: unknown): boolean {
  const type = mediaType(mime);
  if (ACTIVE_TYPES.has(type) || type.endsWith("+xml")) return true;
  const file = foldedName(name);
  if (file.includes(".html") || file.includes(".svg")) return true;
  return file.split(".").slice(1).some((part) => ACTIVE_EXTENSIONS.has(part.trim()));
}

// Whether a client offers to open the file; anything else is only downloaded. An allow list: the last extension is a
// known passive type, the stored type fits it, and no part of the name is active. PDF stays on it on purpose: the
// macOS default viewer does not run a PDF's scripts.
export function isDirectlyOpenable(name: unknown, mime: unknown): boolean {
  if (isActiveContent(name, mime)) return false;
  const file = foldedName(name);
  const dot = file.lastIndexOf(".");
  // No dot, or only a leading one (".env"): no extension.
  if (dot <= 0) return false;
  const extension = file.slice(dot + 1);
  const type = mediaType(mime);
  if (IMAGE_EXTENSIONS.has(extension)) return type.startsWith("image/");
  if (AUDIO_EXTENSIONS.has(extension)) return type.startsWith("audio/");
  if (VIDEO_EXTENSIONS.has(extension)) return type.startsWith("video/");
  if (extension === "pdf") return type === "application/pdf";
  return TEXT_EXTENSIONS.has(extension) && type.startsWith("text/");
}

export function isPreviewableImage(name: unknown, mime: unknown): boolean {
  return PREVIEW_TYPES.has(mediaType(mime)) && !isActiveContent(name, mime);
}

// Upper first: a letter whose capital is another's (U+017F) folds to that one, as in file systems that fold case.
function foldedName(name: unknown): string {
  return safeFileName(name).toUpperCase().toLowerCase();
}

function mediaType(mime: unknown): string {
  return typeof mime === "string" ? mime.split(";", 1)[0]!.trim().toLowerCase() : "";
}
