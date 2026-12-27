import { t } from "./i18n.ts";
// The Explore tool (H6.3a): a read-only search of the project by a sub-agent. What a chat row says about a call, and how
// the sub-agent list names its worker. Shared by the desktop and the phone (and any later skin of the chat), so the
// words are written once. The result comes from a model: everything read from it is data, cut and flattened to one
// line, never interpreted; a result that is not what we expect falls back to the plain row, never throws.

export const EXPLORE_WORKER_NAME = t("Arama");

const AMADEUS_BRIDGE_PREFIX = "mcp__amadeus__";
// explore-<10 hex>. A registered agent that happens to be called so is told apart by the caller (it has a record).
const WORKER_ID = /^explore-[0-9a-f]{10}$/;

export function isExploreWorkerId(id: string): boolean {
  return WORKER_ID.test(id);
}

// Our own tool, bare (native chat) or on the Amadeus bridge; another server's tool of the same name is not ours.
export function isExploreTool(tool: string | undefined): boolean {
  const name = (tool ?? "").toLowerCase();
  return name === "explore" || name === `${AMADEUS_BRIDGE_PREFIX}explore`;
}

const DEPTH_NAMES: Record<string, string> = { quick: t("Hızlı"), medium: t("Orta"), thorough: t("Derin") };
const EXIT_REASONS: Record<string, string> = {
  timeout: t("süre doldu"), turn_limit: t("adım sınırı"), interrupted: t("durduruldu"), no_model: t("uygun model yok"), error: t("hata"),
};

const QUERY_MAX = 60;
const MODEL_MAX = 40;
const PATH_MAX = 200;
const MAX_FINDING_LINES = 50;
// The gateway keeps at most 15 sources; the rest of a list that is longer is not shown.
const MAX_SOURCES = 15;
const TITLE_MAX = 200;
const URL_MAX = 300;
const SUMMARY_MAX = 1500;
// The gateway caps an answer at 8 KiB; anything far larger is not one and is never parsed.
const OUTPUT_MAX = 64 * 1024;

function asRecord(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === "object" && !Array.isArray(value) ? value as Record<string, unknown> : null;
}

// One line, no control characters, cut with an ellipsis.
function clean(value: unknown, max: number): string {
  if (typeof value !== "string") return "";
  // eslint-disable-next-line no-control-regex
  const flat = value.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/gu, " ").replace(/\s+/gu, " ").trim();
  return flat.length > max ? `${flat.slice(0, max - 1).trimEnd()}…` : flat;
}

const capitalize = (word: string) => `${word.charAt(0).toUpperCase()}${word.slice(1)}`;
const CLAUDE_ID = /^claude-([a-z][a-z0-9]*)-(\d+)(?:-(\d{1,2}))?(?:-\d{8})?$/u;
const GPT_ID = /^gpt-(\d+)(?:\.(\d+))?(?:-([a-z][a-z0-9]*(?:-[a-z][a-z0-9]*)*))?$/u;

// A short readable name for a model id; an id that does not parse is shown as it is (cleaned).
export function exploreModelName(id: string): string {
  const text = clean(id, MODEL_MAX);
  const claude = CLAUDE_ID.exec(text);
  if (claude) return `${capitalize(claude[1] as string)} ${claude[2]}${claude[3] !== undefined && claude[3] !== "0" ? `.${claude[3]}` : ""}`;
  const gpt = GPT_ID.exec(text);
  if (gpt) return `GPT-${gpt[1]}${gpt[2] !== undefined && gpt[2] !== "0" ? `.${gpt[2]}` : ""}${gpt[3] ? ` ${capitalize(gpt[3])}` : ""}`;
  return text;
}

interface ExploreResult {
  status: string;
  findings: Record<string, unknown>[];
  // The internet search's answer (H3.5a) has sources where a project answer has findings.
  web: boolean;
  sources: Record<string, unknown>[];
  found: number;
  summary: string;
  unverified: number | null;
  model: string;
  exitReason: string;
  durationMs: number;
}

// The tool's answer; null when it is not one (too large, not JSON, not an object, no status, and neither a findings
// list nor, for an internet search, a sources list).
function parseResult(output: unknown): ExploreResult | null {
  if (typeof output !== "string" || output.length > OUTPUT_MAX || output.trim() === "") return null;
  let parsed: unknown;
  try { parsed = JSON.parse(output); } catch { return null; }
  const record = asRecord(parsed);
  if (!record || typeof record.status !== "string" || record.status === "") return null;
  // A project answer keeps its findings list as it always had; an answer with sources and no findings is a web one.
  const web = !Array.isArray(record.findings) && Array.isArray(record.sources);
  if (!web && !Array.isArray(record.findings)) return null;
  const list = (web ? record.sources : record.findings) as unknown[];
  const unverified = record.unverified;
  return {
    status: record.status,
    web,
    // Only what can be shown is kept; the count is the list's own length.
    findings: web ? [] : list.slice(0, MAX_FINDING_LINES).flatMap((entry) => { const finding = asRecord(entry); return finding ? [finding] : []; }),
    sources: web ? list.slice(0, MAX_SOURCES).flatMap((entry) => { const source = asRecord(entry); return source ? [source] : []; }) : [],
    found: list.length,
    summary: clean(record.summary, SUMMARY_MAX),
    unverified: typeof unverified === "number" && Number.isFinite(unverified) && unverified >= 0 ? Math.floor(unverified) : null,
    model: typeof record.model === "string" ? record.model : "",
    exitReason: typeof record.exit_reason === "string" ? record.exit_reason : "",
    durationMs: typeof record.duration_ms === "number" && Number.isFinite(record.duration_ms) ? record.duration_ms : 0,
  };
}

function elapsed(ms: number): string {
  if (ms <= 0) return "";
  const seconds = Math.max(1, Math.round(ms / 1000));
  if (seconds < 60) return t("{seconds} sn", { seconds });
  return t("{minutes} dk {seconds} sn", { minutes: Math.floor(seconds / 60), seconds: String(seconds % 60).padStart(2, "0") });
}

// The row of an Explore call: "Projede aranıyor: <query>" while it runs, "Projede arandı: <query>" once it ended, and a
// description line with the depth and, when the answer is readable, model, time, finding counts and why it fell short.
export function exploreActivity(item: { input?: unknown; output?: unknown; completed?: boolean; isError?: boolean }): { label: string; description?: string } {
  const input = asRecord(item.input);
  const query = clean(input?.query, QUERY_MAX);
  const depthKey = typeof input?.depth === "string" ? input.depth : "";
  const depth = Object.hasOwn(DEPTH_NAMES, depthKey) ? DEPTH_NAMES[depthKey] as string : t("Orta");
  // An internet search says so from the call's own where, or, once it ended, from the shape of its answer.
  const result = item.completed ? parseResult(item.output) : null;
  const web = input?.where === "web" || result?.web === true;
  const head = web
    ? (item.completed ? t("İnternette arandı") : t("İnternette aranıyor"))
    : (item.completed ? t("Projede arandı") : t("Projede aranıyor"));
  const label = query ? `${head}: ${query}` : head;
  if (!item.completed) return { label, description: depth };
  if (!result) return { label, description: item.isError ? t("{depth} · arama yapılamadı", { depth }) : depth };
  const parts = [depth];
  const model = exploreModelName(result.model);
  if (model) parts.push(model);
  const time = elapsed(result.durationMs);
  if (time) parts.push(time);
  const found = result.found;
  if (result.web) {
    parts.push(found === 0 ? t("kaynak yok") : t("{found} kaynak", { found }));
  } else {
    const unverified = result.unverified ?? result.findings.filter((finding) => finding.verified === false).length;
    parts.push(found === 0 ? t("bulgu yok") : `${t("{found} bulgu", { found })}${unverified > 0 ? t(", {unverified} doğrulanamadı", { unverified }) : ""}`);
  }
  if (result.status === "partial" || result.status === "failed") {
    const reason = Object.hasOwn(EXIT_REASONS, result.exitReason) ? EXIT_REASONS[result.exitReason] as string : t("hata");
    parts.push(`${result.status === "partial" ? t("Eksik") : t("Başarısız")}: ${reason}`);
  }
  return { label, description: parts.join(" · ") };
}

// Whether the output is an Explore answer we can read (so a skin may show findings instead of the raw text).
export function isExploreResult(output: unknown): boolean {
  return parseResult(output) !== null;
}

// The findings of a finished call as "path:line" (just "path" when the model gave no line); never the quote or the note.
export function exploreFindingLines(output: unknown): string[] {
  const result = parseResult(output);
  if (!result) return [];
  const lines: string[] = [];
  for (const finding of result.findings) {
    const path = clean(finding.path, PATH_MAX);
    if (!path) continue;
    const line = finding.line;
    lines.push(typeof line === "number" && Number.isInteger(line) && line > 0 ? `${path}:${line}` : path);
    if (lines.length >= MAX_FINDING_LINES) break;
  }
  return lines;
}

// The host of an http or https address; "" for anything else or an address that does not parse (never throws).
function domainOf(address: string): string {
  try {
    const url = new URL(address);
    return url.protocol === "http:" || url.protocol === "https:" ? url.hostname : "";
  } catch {
    return "";
  }
}

// A source as plain text lines: its title and domain, then its address. The address is text only (no link is made);
// a source with no address says nothing worth showing and is left out, a broken one still shows as the text it is.
function sourceLines(source: Record<string, unknown>): string[] {
  const address = clean(source.url, URL_MAX);
  if (!address) return [];
  const title = clean(source.title, TITLE_MAX);
  const domain = domainOf(address);
  const head = title && domain ? `${title} · ${domain}` : title || domain;
  return head ? [head, address] : [address];
}

// The opened row of an internet search: the summary, then each source (title and domain, address), then how many more
// there were. Nothing in it is interpreted.
function webDetailLines(result: ExploreResult): string[] {
  const lines = result.sources.flatMap(sourceLines);
  const more = result.found - Math.min(result.found, MAX_SOURCES);
  if (more > 0) lines.push(t("ve {more} kaynak daha", { more }));
  if (result.summary) return [result.summary, ...lines];
  return lines.length > 0 ? lines : [t("Kaynak yok")];
}

// What the opened row shows instead of the raw answer: the worker's summary, then the findings as "path:line". Plain
// text lines, to be rendered as text. Empty when the output is not a readable answer (the caller keeps the plain text).
export function exploreDetailLines(output: unknown): string[] {
  const result = parseResult(output);
  if (!result) return [];
  if (result.web) return webDetailLines(result);
  const lines = exploreFindingLines(output);
  if (result.found > lines.length) lines.push(t("ve {found} bulgu daha", { found: result.found - lines.length }));
  if (result.summary) return [result.summary, ...lines];
  return lines.length > 0 ? lines : [t("Bulgu yok")];
}
