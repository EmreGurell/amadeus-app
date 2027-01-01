import { t } from "./i18n.ts";
// The Workflow tool (H7.4a): a short program the model wrote, which called the read tools itself. What a chat row says
// about a call, shared by the desktop and the phone. The answer comes from a model's program: everything read from it is
// data, cut and never interpreted; an answer that is not what we expect stays plain text, never throws.

const AMADEUS_BRIDGE_PREFIX = "mcp__amadeus__";
const TITLE_MAX = 80;
// The gateway caps an answer at 30 000 characters; anything far larger is not one and is never parsed.
const OUTPUT_MAX = 64 * 1024;

// Our own tool, bare (native chat) or on the Amadeus bridge; another server's tool of the same name is not ours.
export function isWorkflowTool(tool: string | undefined): boolean {
  const name = (tool ?? "").toLowerCase();
  return name === "workflow" || name === `${AMADEUS_BRIDGE_PREFIX}workflow`;
}

interface WorkflowResult {
  status: string;
  result: unknown;
  logs: string[];
  calls: number | null;
  explores: number;
  agents: number;
  note: string;
}

// The tool's answer; null when it is not one (too large, not JSON, not an object, no status).
function parseResult(output: unknown): WorkflowResult | null {
  if (typeof output !== "string" || output.length > OUTPUT_MAX) return null;
  let parsed: unknown;
  try { parsed = JSON.parse(output); } catch { return null; }
  if (parsed === null || typeof parsed !== "object" || Array.isArray(parsed)) return null;
  const record = parsed as Record<string, unknown>;
  if (typeof record.status !== "string" || record.status === "") return null;
  const calls = record.calls;
  const count = (value: unknown) => typeof value === "number" && Number.isInteger(value) && value > 0 ? value : 0;
  return {
    explores: count(record.explores),
    agents: count(record.agents),
    status: record.status,
    result: record.result,
    logs: Array.isArray(record.logs) ? record.logs.filter((line): line is string => typeof line === "string") : [],
    calls: typeof calls === "number" && Number.isInteger(calls) && calls >= 0 ? calls : null,
    note: typeof record.note === "string" ? record.note : "",
  };
}

// One line, no control characters, cut with an ellipsis.
function clean(value: unknown): string {
  if (typeof value !== "string") return "";
  // eslint-disable-next-line no-control-regex
  const flat = value.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029]+/gu, " ").replace(/\s+/gu, " ").trim();
  return flat.length > TITLE_MAX ? `${flat.slice(0, TITLE_MAX - 1).trimEnd()}…` : flat;
}

// "İş akışı çalışıyor: <title>" while it runs, then "çalıştı" or, when it did not end well, "yarım kaldı"; a finished
// call with a readable answer says how many tool calls it made.
export function workflowActivity(item: { input?: unknown; output?: unknown; completed?: boolean; isError?: boolean }): { label: string; description?: string } {
  const input = item.input !== null && typeof item.input === "object" && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : null;
  const title = clean(input?.title);
  const result = item.completed ? parseResult(item.output) : null;
  // Started in the background (H7.4d): the answer comes later.
  const goesOn = result?.status === "running";
  const fell = result ? result.status !== "ok" : item.isError === true;
  const head = !item.completed ? t("İş akışı çalışıyor") : goesOn ? t("İş akışı arka planda sürüyor") : fell ? t("İş akışı yarım kaldı") : t("İş akışı çalıştı");
  const label = title ? `${head}: ${title}` : head;
  if (!result || result.calls === null) return { label };
  const searches = result.explores > 0 ? t(", {n} arama", { n: result.explores }) : "";
  const helpers = result.agents > 0 ? t(", {n} yardımcı bot işi", { n: result.agents }) : "";
  return { label, description: t("{calls} araç çağrısı{searches}", { calls: result.calls, searches: searches + helpers }) };
}

export function isWorkflowResult(output: unknown): boolean {
  return parseResult(output) !== null;
}

// What the opened row shows instead of the raw answer: the program's result, its log and the note, as plain text.
// Empty when the output is not a readable answer (the caller keeps the plain text).
export function workflowDetailLines(output: unknown): string[] {
  const result = parseResult(output);
  if (!result) return [];
  const lines: string[] = [];
  if (typeof result.result === "string") lines.push(result.result);
  else if (result.result !== null && result.result !== undefined) lines.push(JSON.stringify(result.result, null, 2));
  if (result.logs.length > 0) lines.push(t("Günlük:"), ...result.logs);
  if (result.note) lines.push(result.note);
  return lines.length > 0 ? lines : [t("Sonuç yok")];
}
