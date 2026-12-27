import { ApiError } from "@/lib/api";
import { t, tKey } from "@amadeus/chat-core/i18n";

const MAX_DETAIL_LENGTH = 200;
const TRANSPORT_FAILURE = tKey("İstek tamamlanamadı");

const PATH_MASK = t("<yol>");
const SECRET_MASK = t("<gizli>");

// Trailing punctuation (Go's `"<url>": dial …`) is not part of the URL and stays.
const URL_RE = /\b([a-z][a-z0-9+.-]*):\/\/([^\s"'<>()]+?)([:.,;]*)(?=[\s"'<>()]|$)/gi;
const AUTHORIZATION_RE = /\b(authorization)(\s*[:=]\s*)(?:(?:bearer|basic|token)\s+)?[^\s,;]+/gi;
const BEARER_RE = /\bbearer\s+[A-Za-z0-9._~+/=-]+/gi;
// `token=…`, `api_key: …`, `password="…"`: the name stays, the value goes.
const NAMED_SECRET_RE = /\b([\w-]*(?:token|key|secret|password|passwd|pwd))(\s*[=:]\s*)("[^"]*"|'[^']*'|[^\s,;]+)/gi;
const KNOWN_PREFIX_RES = [
  /\b(?:sk|pk|rk)[-_][A-Za-z0-9_-]{8,}/gi,
  /\bgh[pousr]_[A-Za-z0-9]{16,}/g,
  /\bgithub_pat_[A-Za-z0-9_]{20,}/g,
  /\bxox[abprs]-[A-Za-z0-9-]{8,}/g,
  /\bAKIA[0-9A-Z]{16}\b/g,
];
const JWT_RES = [
  /\beyJ[A-Za-z0-9_-]*\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]*/g,
  /\b[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b/g,
];
const EMAIL_RE = /[\w.+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+/g;
// A path can hold spaces and quotes ("/Users/x/My' Files/k.txt"), so neither ends it. A path that starts right
// after an opening quote runs to the same closing quote. Any other path, including a quoted one whose closing quote
// never comes, runs to the first ": " (Go's "open <path>: <reason>"), line end or text end. Words after an unquoted
// path can go with it; showing less is the safe side.
const PATH_ROOT = String.raw`(?:~\/|[A-Za-z]:\\|[fF][iI][lL][eE]:\/\/|\/(?:Users|home|private|var|tmp|etc|opt|root|Volumes)(?=[\/\s"'\x60<>(),;:]|$))`;
const QUOTED_PATH_RE = new RegExp(String.raw`(["'\x60])${PATH_ROOT}[^\r\n]*?(?=\1)`, "g");
// Runs after QUOTED_PATH_RE, so an unclosed quote's path keeps the quote and is masked here.
const PATH_RE = new RegExp(String.raw`(?<![\w.:/~-])${PATH_ROOT}(?:(?!:\s|:$)[^\r\n])*`, "g");
// An unbroken hex/base64 run of 24+ characters that mixes letters and digits; a UUID is left as it is.
const BLOB_RE = /(?<![\w+/=-])[A-Za-z0-9+/_-]{24,}={0,2}(?![\w+/=-])/g;
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

// A URL keeps its scheme, host and path; its credentials, query and fragment go. A file URL was already masked
// as a path.
function safeUrl(_match: string, scheme: string, rest: string, trailing: string): string {
  const beforeQuery = rest.split(/[?#]/, 1)[0];
  const slash = beforeQuery.indexOf("/");
  const authority = slash === -1 ? beforeQuery : beforeQuery.slice(0, slash);
  const path = slash === -1 ? "" : beforeQuery.slice(slash);
  return `${scheme}://${authority.slice(authority.lastIndexOf("@") + 1)}${path}${trailing}`;
}

// Masks what a server's short reason or an error text can carry by accident: absolute paths, URL credentials and
// queries, and secret-looking values. The app's own fixed texts contain none of these and pass through unchanged.
export function redactSensitive(text: string): string {
  // Paths go first: a path runs past spaces and must not be split by the URL or secret rules.
  let out = text.replace(QUOTED_PATH_RE, `$1${PATH_MASK}`)
    .replace(PATH_RE, PATH_MASK)
    .replace(URL_RE, safeUrl)
    .replace(AUTHORIZATION_RE, `$1$2${SECRET_MASK}`)
    .replace(BEARER_RE, `Bearer ${SECRET_MASK}`)
    .replace(NAMED_SECRET_RE, (match, name: string, sep: string, value: string) =>
      value === SECRET_MASK ? match : `${name}${sep}${SECRET_MASK}`);
  for (const re of [...KNOWN_PREFIX_RES, ...JWT_RES]) out = out.replace(re, SECRET_MASK);
  return out.replace(EMAIL_RE, SECRET_MASK)
    .replace(BLOB_RE, (match) =>
      /\d/.test(match) && /[A-Za-z]/.test(match) && !UUID_RE.test(match) ? SECRET_MASK : match);
}

// Masks first, then bounds the length, so a cut never leaves half a secret on screen.
function oneLine(text: string): string {
  const flat = redactSensitive(text).replace(/\s+/g, " ").trim();
  return flat.length > MAX_DETAIL_LENGTH ? `${flat.slice(0, MAX_DETAIL_LENGTH - 1)}…` : flat;
}

// Only the short reason field of a JSON error body: the backend's `message` (Nest may send a list), else the
// gateway's `error`. Anything else in the body (tokens, paths, echoed input) is never shown.
function bodyReason(body: string): string | null {
  let value: unknown;
  try { value = JSON.parse(body); } catch { return null; }
  if (!value || typeof value !== "object") return null;
  const { message, error } = value as { message?: unknown; error?: unknown };
  const reason = typeof message === "string" ? message
    : Array.isArray(message) && message.every((part) => typeof part === "string") ? message.join("; ")
      : typeof error === "string" ? error : null;
  return reason && reason.trim() ? oneLine(reason) : null;
}

function statusSummary(status: number, body: string): string {
  const reason = bodyReason(body);
  return reason ? `HTTP ${status}: ${reason}` : `HTTP ${status}`;
}

// The fixed connection and timeout texts the native layer (src-tauri/src/api.rs) puts before its raw error:
// "<service>'e ulaşılamadı: <error>" for backend/gateway/ollama (`ProxyService::name`), the attachment upload's
// "Gateway'e ulaşılamadı: <error>", and the bare "İstek zaman aşımına uğradı". The detail is never shown: it
// after the colon names the request URL and can carry a token. The left side is what the native layer sends; the right
// side is what the person reads: the app's own service has one name on screen.
const NATIVE_FAILURES: [prefix: string, shown: string][] = [
  ["backend'e ulaşılamadı", tKey("Amadeus servisine ulaşılamadı")],
  ["gateway'e ulaşılamadı", tKey("Amadeus servisine ulaşılamadı")],
  ["Gateway'e ulaşılamadı", tKey("Amadeus servisine ulaşılamadı")],
  ["ollama'e ulaşılamadı", tKey("Ollama'ya ulaşılamadı")],
  ["İstek zaman aşımına uğradı", tKey("İstek zaman aşımına uğradı")],
];

function nativeFailure(text: string): string | null {
  return NATIVE_FAILURES.find(([prefix]) => text === prefix || text.startsWith(`${prefix}:`))?.[1] ?? null;
}

// The Tauri side reports a non-2xx stream response as "HTTP <status>: <raw body>".
function httpText(text: string): string | null {
  const http = /^HTTP (\d{3}): ([\s\S]*)$/.exec(text);
  return http ? statusSummary(Number(http[1]), http[2]) : null;
}

// A caught error as the chat may show it or write it into a transcript (which is then saved to the backend).
// ApiError's message is the server's raw response body, a native stream failure is a bare string carrying that body
// ("HTTP 500: <body>") or a request URL, and other errors can quote a response (a JSON parse error quotes the text
// it failed on). It is Turkish, as a transcript is stored; what shows it passes it through shownNoticeText. So only these get through: the HTTP status with the body's own short reason, the app's own fixed
// messages (plain `Error`s it throws), or the error type's name. Callers log the raw error to the console.
export function describeError(error: unknown): string {
  if (error instanceof ApiError) {
    // Status 0 wraps a transport failure whose text is the native layer's, URL included.
    if (error.status === 0) return nativeFailure(error.raw) ?? TRANSPORT_FAILURE;
    return statusSummary(error.status, error.raw);
  }
  if (error instanceof Error) {
    if (Object.getPrototypeOf(error) === Error.prototype && error.message.trim()) {
      // A native "HTTP <status>: <body>" text wrapped in a plain Error still carries the body.
      return httpText(error.message) ?? oneLine(error.message);
    }
    return error.name || "Error";
  }
  // The native stream command rejects with its own text: an HTTP failure, or a connection/read failure.
  if (typeof error === "string") return httpText(error) ?? nativeFailure(error) ?? TRANSPORT_FAILURE;
  return tKey("Bilinmeyen hata");
}
