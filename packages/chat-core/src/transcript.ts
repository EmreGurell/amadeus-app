import { approvalPartFields, type ApprovalPart } from "./approval-parts.ts";
import type { AttachmentMetadata } from "./attachment.ts";
import { oneLine } from "./plain-text.ts";
import { knownTime, limitFieldsFromSnake, limitFieldsToSnake, type LimitFields } from "./usage-limit.ts";
import { t, tKey, tServer } from "./i18n.ts";

export type ItemKind = "user" | "room_update" | "text" | "thinking" | "tool" | "image" | "error" | "stopped" | "done" | "approval" | "waiting_account" | "fast_warning" | "compact" | "user_notice" | "user_file" | "user_artifact";
export type CompactTrigger = "manual" | "auto";
// "answered" and "dismissed" close a question card (AskUserQuestion, see question.ts), never an approval;
// "installed" and "dismissed" close a plugin install request (plugin-install-request.ts).
export type ApprovalDecision = "once" | "session" | "always" | "deny" | "canceled" | "auto" | "answered" | "dismissed" | "installed";
// What a person can answer on a card. "session" still exists on old transcripts (ApprovalDecision) but is no longer offered.
export type ApprovalChoice = Extract<ApprovalDecision, "once" | "always" | "deny">;

export interface ImageAttachmentMetadata extends AttachmentMetadata {
  width?: number;
  height?: number;
}

export const USER_STOPPED_TEXT = tKey("Durduruldu");
// Transcripts saved before the stop marker existed hold the stop as an "error" with this exact text.
const LEGACY_STOPPED_TEXT = "Yanıt akışı durduruldu.";

export interface TranscriptItem {
  id: string;
  kind: ItemKind;
  text?: string;
  tool?: string;
  callId?: string;
  input?: unknown;
  output?: string;
  completed?: boolean;
  isError?: boolean;
  code?: string;
  costUsd?: number | null;
  inputTokens?: number;
  outputTokens?: number;
  // How full the model's context was after the turn's last model call (done items only, when the gateway
  // reports it; never estimated). Stored in the wire item's input, as the message schema has no column for it.
  contextTokens?: number;
  contextWindow?: number;
  // Where that context went, by category (done items only, when the gateway reported it). Stored next to the
  // context numbers as input.context_breakdown.
  contextBreakdown?: ContextBreakdown;
  // Where the provider's conversation stood when the turn ended (done items only, when the gateway reported
  // it): a later chat can branch from this point with the full context (H2.8c). Stored as input.fork_anchor.
  forkAnchor?: string;
  // A provider's context compaction (compact items only); each field only when the gateway reported it.
  compactTrigger?: CompactTrigger;
  preTokens?: number;
  postTokens?: number;
  // A native compaction with a separate compaction model configured (H3.2a): the model that wrote the summary,
  // or why the chat's own model wrote it instead. Stored as input.compact_model / input.compact_fallback.
  compactModel?: string;
  compactFallback?: string;
  approvalId?: string;
  risk?: string;
  summary?: string;
  signatures?: string[];
  onceOnly?: boolean;
  // A Bash chain's parts and why "always" is not offered (approval items only, K2; read through approval-parts.ts).
  parts?: ApprovalPart[];
  alwaysUnavailableReason?: string;
  brand?: string;
  retryAt?: string;
  // Structured fields of a terminal error (error items only; H3.2c, L1): errorClass ("rate_limited" |
  // "quota_exhausted" | "payment_required" | "auth"), the account (display label) and brand it ran on, retryAt with
  // retrySource ("provider" | "usage_window" | "retry_after" | "estimate"), the usage window that is full
  // (limitWindow) and whether this chat has another account to use (hasFallback). A usage limit carries code
  // "usage_limit". Stored in the wire item's input (usage-limit.ts), so a reloaded chat draws the same card.
  errorClass?: string;
  account?: string;
  retrySource?: string;
  limitWindow?: string;
  hasFallback?: boolean;
  // An account switch notice (fast_warning from account_switch, H3.2c; L1): the accounts it moved between (ids, as
  // the gateway sends them) and why (errorClass). A client writes its own line from these with the accounts' display
  // labels; text keeps the gateway's line for readers without them and for notices stored before the fields.
  fromAccount?: string;
  toAccount?: string;
  decision?: ApprovalDecision;
  approvalError?: string;
  // Continue mode the answer carried (plan approvals only; empty on a rejection).
  mode?: string;
  // What the person answered (question cards only, decision "answered"). Keyed by question text.
  answers?: Record<string, string | string[]>;
  attachments?: ImageAttachmentMetadata[];
  // A notice to the person (user_notice items only, H7.3a): the notice's own id, its optional title and when it was
  // sent (RFC 3339, as the gateway wrote it); text is its message. Stored in the wire item's input
  // (notice_id, title, at).
  noticeId?: string;
  title?: string;
  at?: string;
  // Files handed to the person (user_file items only, H7.3c-1): the delivery's own id and its optional caption; `at`
  // above is when they were sent, the files are the item's attachments (so deleting the chat releases them like any
  // other). Stored in the wire item's input (file_id, caption, at) and attachments; text stays empty.
  fileId?: string;
  caption?: string;
  // A page shown to the person (user_artifact items only, H7.3d-1): the artifact, which of its versions this is and the
  // publication's own id; `title` and `at` above are the page's title and when it was shown, the page itself is the
  // item's one attachment. An update is an item of its own with the same artifactId. Stored in the wire item's input
  // (artifact_id, publish_id, version, title, at) and attachments; text stays empty.
  artifactId?: string;
  publishId?: string;
  version?: number;
  // Who sent it, when it was not the chat's own model: a sub-agent's name on its notices, files and pages (H7.3e-1,
  // subagent-delivery.ts). Such items live in a view of the sub-agent's log and are not stored.
  sourceName?: string;
  // The automation that sent it (user_notice items of its result chat, H7.3e-3, and the text item of an accepted
  // result, H7.2d); the backend writes it, in the wire item's input.
  source?: AutomationSource;
}

// The rule and its name when the notice was sent; the name can be empty (the rule was deleted).
export interface AutomationSource { kind: "automation"; id: number; name: string }

export interface StreamEvent {
  seq?: number;
  type: "text" | "thinking" | "tool_use" | "tool_result" | "error" | "done" | "approval_request" | "waiting_account" | (string & {});
  delta?: string;
  tool?: string;
  call_id?: string;
  input?: unknown;
  output?: string;
  is_error?: boolean;
  code?: string;
  message?: string;
  cli_session_id?: string;
  // done: the turn's branch point (see TranscriptItem.forkAnchor).
  fork_anchor?: string;
  // session, on a branch's first turn: "session" when the turn runs on a real branch of the parent's provider
  // session, "rebuilt" when it runs on the rebuilt context. Absent from older gateways.
  fork_mode?: string;
  fast_mode_state?: string;
  fast_mode_disabled_reason?: string;
  cost_usd?: number;
  input_tokens?: number;
  output_tokens?: number;
  context_tokens?: number;
  context_window?: number;
  // Raw from the gateway; read through parseContextBreakdown.
  context_breakdown?: unknown;
  compact_trigger?: string;
  pre_tokens?: number;
  post_tokens?: number;
  compact_model?: string;
  compact_fallback?: string;
  approval_id?: string;
  session_id?: string;
  decision?: ApprovalDecision;
  mode?: string;
  risk?: string;
  summary?: string;
  signatures?: string[];
  once_only?: boolean;
  // approval_request of a Bash chain (K2). Raw from the gateway; read through approvalPartFields.
  parts?: unknown;
  always_unavailable_reason?: unknown;
  // approval_request: "question" for a question the model asks (AskUserQuestion); absent on approvals.
  kind?: string;
  // approval.decided of an answered question: the answers, keyed by question text.
  answers?: Record<string, string | string[]>;
  brand?: string;
  retry_at?: string;
  status?: "in_progress" | "completed" | "failed";
  attachment?: ImageAttachmentMetadata;
  // user_message: the id the client gave the message it handed to the running turn (N41).
  input_id?: string;
  // done / terminal error of a main chat turn: messages given to the turn that the model never started on.
  unprocessed_inputs?: string[];
  // account_switch (native main chat, H3.2c): the accounts' names and why; message is the human line.
  from_account?: string;
  to_account?: string;
  // account_switch, and the terminal error of a native main chat turn no account could serve: why.
  error_class?: string;
  // That terminal error: the account tried last (with retry_at when one is expected back); done: the account
  // that served the turn.
  account?: string;
  // Terminal error of a usage limit (L1, with code "usage_limit"): how sure retry_at is, the full usage window, and
  // whether the chat could use another account. waiting_account may carry retry_source and account too.
  retry_source?: string;
  limit_window?: string;
  has_fallback?: boolean;
  // plan_mode (H5.1f): the chat's plan state now (true: the model entered plan mode) and who set it ("model" | "user");
  // message is the model's reason, possibly empty.
  plan_mode?: boolean;
  plan_source?: string;
  // goal (H7.1a/b): what changed ("created", "completed", "limited", ...; read the goal itself for any other value) and
  // the goal as it is now, the same object GET /v1/chat/goal answers (null once cleared). message is the notice line.
  goal_change?: string;
  goal?: unknown;
  // user_notice (H7.3a): the notice's id, its optional title and when it was sent; message is its text (one line,
  // masked by the gateway).
  id?: string;
  title?: string;
  at?: string;
  // user_file (H7.3c-1): id and at as above, the files as the gateway sent them ({attachment_id, name, mime, size};
  // read through sentFiles) and the optional caption (one line, masked by the gateway).
  files?: unknown;
  caption?: string;
  // user_artifact (H7.3d-1): id, title and at as above, the artifact, the version and the stored page (read through
  // artifactPage).
  artifact_id?: string;
  version?: number;
  attachment_id?: string;
  size?: number;
}

export const PLAN_MODE_ENTERED_TEXT = tKey("Plan moduna geçildi");

// The chat's plan state a plan_mode event reports; undefined for any other event or one without the field.
export function planModeOfEvent(event: StreamEvent): boolean | undefined {
  return event.type === "plan_mode" && typeof event.plan_mode === "boolean" ? event.plan_mode : undefined;
}

export interface WireItem {
  id?: string;
  kind: string;
  text: string | null;
  tool: string | null;
  input: unknown;
  output: string | null;
  is_error: boolean | null;
  cost_usd: number | null;
  input_tokens: number | null;
  output_tokens: number | null;
  attachments?: ImageAttachmentMetadata[] | null;
}

export interface TranscriptState {
  items: TranscriptItem[];
  openTextId: string | null;
  openThinkingId: string | null;
}

export const emptyTranscript: TranscriptState = {
  items: [], openTextId: null, openThinkingId: null,
};

type Action =
  | { type: "reset"; items: TranscriptItem[] }
  | { type: "user"; id: string; text: string; kind?: "room_update"; input?: unknown; attachments?: AttachmentMetadata[] }
  | { type: "event"; id: string; event: StreamEvent }
  | { type: "approval"; approvalId: string; decision?: ApprovalDecision; mode?: string; error?: string;
    answers?: Record<string, string | string[]> };

const isRecord = (value: unknown): value is Record<string, unknown> => typeof value === "object" && value !== null;
const tokenCount = (value: unknown): value is number => typeof value === "number" && Number.isSafeInteger(value) && value >= 0;

// The gateway's done.context_breakdown, checked field by field. Ids and kinds the client does not know are kept
// as they are (the UI shows the raw id); an entry with a missing name or a negative or broken count is dropped,
// and a breakdown with nothing left is no breakdown.
export type ContextCategoryKind = "used" | "free" | "buffer" | "deferred" | (string & {});
export interface ContextCategory { id: string; kind: ContextCategoryKind; tokens: number }
export interface ContextMessageTokens {
  toolCallTokens?: number; toolResultTokens?: number; attachmentTokens?: number;
  assistantTokens?: number; userTokens?: number; otherTokens?: number;
}
export interface ContextBreakdown {
  source?: string;
  categories: ContextCategory[];
  mcpServers: { server: string; tokens: number }[];
  memoryFiles: { name: string; tokens: number }[];
  messages?: ContextMessageTokens;
  autocompactThreshold?: number;
}

const MESSAGE_FIELDS = [
  ["tool_call_tokens", "toolCallTokens"], ["tool_result_tokens", "toolResultTokens"],
  ["attachment_tokens", "attachmentTokens"], ["assistant_tokens", "assistantTokens"],
  ["user_tokens", "userTokens"], ["other_tokens", "otherTokens"],
] as const;

const nonEmpty = (value: unknown): value is string => typeof value === "string" && value.trim() !== "";

function entries<T>(raw: unknown, read: (entry: Record<string, unknown>) => T | null): T[] {
  if (!Array.isArray(raw)) return [];
  return raw.flatMap((entry) => {
    const parsed = isRecord(entry) ? read(entry) : null;
    return parsed ? [parsed] : [];
  });
}

export function parseContextBreakdown(raw: unknown): ContextBreakdown | undefined {
  if (!isRecord(raw)) return undefined;
  const categories = entries(raw.categories, (entry) => nonEmpty(entry.id) && nonEmpty(entry.kind) && tokenCount(entry.tokens)
    ? { id: entry.id, kind: entry.kind, tokens: entry.tokens } : null);
  const mcpServers = entries(raw.mcp_servers, (entry) => nonEmpty(entry.server) && tokenCount(entry.tokens)
    ? { server: entry.server, tokens: entry.tokens } : null);
  const memoryFiles = entries(raw.memory_files, (entry) => nonEmpty(entry.name) && tokenCount(entry.tokens)
    ? { name: entry.name, tokens: entry.tokens } : null);
  const messages: ContextMessageTokens = {};
  if (isRecord(raw.messages)) {
    for (const [wire, field] of MESSAGE_FIELDS) {
      const value = raw.messages[wire];
      if (tokenCount(value)) messages[field] = value;
    }
  }
  const hasMessages = Object.keys(messages).length > 0;
  if (categories.length === 0 && mcpServers.length === 0 && memoryFiles.length === 0 && !hasMessages) return undefined;
  return {
    ...(nonEmpty(raw.source) ? { source: raw.source } : {}),
    categories, mcpServers, memoryFiles,
    ...(hasMessages ? { messages } : {}),
    ...(tokenCount(raw.autocompact_threshold) && raw.autocompact_threshold > 0 ? { autocompactThreshold: raw.autocompact_threshold } : {}),
  };
}

// The same object in the gateway's (and the stored input's) shape.
export function contextBreakdownToWire(breakdown: ContextBreakdown): Record<string, unknown> {
  const messages: Record<string, number> = {};
  for (const [wire, field] of MESSAGE_FIELDS) {
    const value = breakdown.messages?.[field];
    if (value !== undefined) messages[wire] = value;
  }
  return {
    ...(breakdown.source ? { source: breakdown.source } : {}),
    categories: breakdown.categories.map(({ id, kind, tokens }) => ({ id, kind, tokens })),
    ...(breakdown.mcpServers.length ? { mcp_servers: breakdown.mcpServers.map(({ server, tokens }) => ({ server, tokens })) } : {}),
    ...(breakdown.memoryFiles.length ? { memory_files: breakdown.memoryFiles.map(({ name, tokens }) => ({ name, tokens })) } : {}),
    ...(Object.keys(messages).length ? { messages } : {}),
    ...(breakdown.autocompactThreshold !== undefined ? { autocompact_threshold: breakdown.autocompactThreshold } : {}),
  };
}

// The compact fields worth keeping from a stream event or a stored item's input: unreported or malformed
// values are left out rather than shown as zero.
function compactFields(raw: unknown): Pick<TranscriptItem, "compactTrigger" | "preTokens" | "postTokens" | "compactModel" | "compactFallback"> {
  if (!isRecord(raw)) return {};
  return {
    ...(raw.compact_trigger === "manual" || raw.compact_trigger === "auto" ? { compactTrigger: raw.compact_trigger } : {}),
    ...(tokenCount(raw.pre_tokens) && raw.pre_tokens > 0 ? { preTokens: raw.pre_tokens } : {}),
    ...(tokenCount(raw.post_tokens) && raw.post_tokens > 0 ? { postTokens: raw.post_tokens } : {}),
    ...(nonEmpty(raw.compact_model) ? { compactModel: raw.compact_model.trim() } : {}),
    ...(nonEmpty(raw.compact_fallback) ? { compactFallback: raw.compact_fallback.trim() } : {}),
  };
}

// done and compact items keep their numbers in the wire item's input, next to anything already there
// (the turn checkpoint can live on any item's input).
function wireInput(item: TranscriptItem): unknown {
  const extra: Record<string, unknown> = {};
  if (item.kind === "done" && tokenCount(item.contextTokens) && tokenCount(item.contextWindow) && item.contextWindow > 0) {
    extra.context_tokens = item.contextTokens;
    extra.context_window = item.contextWindow;
  }
  if (item.kind === "done" && item.contextBreakdown) extra.context_breakdown = contextBreakdownToWire(item.contextBreakdown);
  if (item.kind === "done" && nonEmpty(item.forkAnchor)) extra.fork_anchor = item.forkAnchor;
  if (item.kind === "error") Object.assign(extra, limitFieldsToSnake(errorFields(item)));
  if (item.kind === "fast_warning") {
    if (item.fromAccount) extra.from_account = item.fromAccount;
    if (item.toAccount) extra.to_account = item.toAccount;
    if (item.errorClass && (item.fromAccount || item.toAccount)) extra.error_class = item.errorClass;
  }
  if (item.kind === "user_notice") {
    if (item.noticeId) extra.notice_id = item.noticeId;
    if (item.title) extra.title = item.title;
    if (item.at) extra.at = item.at;
    if (item.source) extra.source = item.source;
  }
  if (item.kind === "user_file") {
    if (item.fileId) extra.file_id = item.fileId;
    if (item.caption) extra.caption = item.caption;
    if (item.at) extra.at = item.at;
  }
  if (item.kind === "user_artifact") {
    if (item.artifactId) extra.artifact_id = item.artifactId;
    if (item.publishId) extra.publish_id = item.publishId;
    if (item.version) extra.version = item.version;
    if (item.title) extra.title = item.title;
    if (item.at) extra.at = item.at;
  }
  if (item.kind === "compact") {
    if (item.compactTrigger) extra.compact_trigger = item.compactTrigger;
    if (item.preTokens !== undefined) extra.pre_tokens = item.preTokens;
    if (item.postTokens !== undefined) extra.post_tokens = item.postTokens;
    if (item.compactModel) extra.compact_model = item.compactModel;
    if (item.compactFallback) extra.compact_fallback = item.compactFallback;
  }
  if (Object.keys(extra).length === 0) return item.input ?? null;
  return { ...(isRecord(item.input) ? item.input : {}), ...extra };
}

function contextFromInput(input: unknown): Pick<TranscriptItem, "contextTokens" | "contextWindow" | "contextBreakdown" | "forkAnchor"> {
  if (!isRecord(input)) return {};
  const extra = { ...withBreakdown(input.context_breakdown), ...withForkAnchor(input.fork_anchor) };
  // A zero window cannot give a percentage; drop it like an unreported one.
  if (!tokenCount(input.context_tokens) || !tokenCount(input.context_window) || input.context_window === 0) return extra;
  return { contextTokens: input.context_tokens, contextWindow: input.context_window, ...extra };
}

function withForkAnchor(raw: unknown): Pick<TranscriptItem, "forkAnchor"> {
  return nonEmpty(raw) ? { forkAnchor: raw } : {};
}

// The point a chat branching after items starts from: the anchor of the done that ends them, when the last thing
// in them is a turn that finished well (H2.8c). A turn that stopped, failed or never finished leaves no point: the
// provider's conversation does not end where the transcript does. Bookkeeping items the turn adds after its done
// (a fast mode warning) do not count.
export function forkAnchorOf(items: TranscriptItem[]): string | undefined {
  for (let index = items.length - 1; index >= 0; index -= 1) {
    const item = items[index];
    if (!item) continue;
    if (item.kind === "fast_warning" || item.kind === "waiting_account" || item.kind === "approval") continue;
    return item.kind === "done" && nonEmpty(item.forkAnchor) ? item.forkAnchor : undefined;
  }
  return undefined;
}

function withBreakdown(raw: unknown): Pick<TranscriptItem, "contextBreakdown"> {
  const breakdown = parseContextBreakdown(raw);
  return breakdown ? { contextBreakdown: breakdown } : {};
}

// A user message the model read while its turn ran (N41): it belongs to that turn, does not open one, and is
// marked in its input (the message schema has no column for it), the way done items keep their extras.
export const MID_TURN_INPUT_KEY = "mid_turn";

// Takes a stored (wire) item as well as a transcript item.
export function isMidTurnUser(item: { kind: string; input?: unknown } | undefined): boolean {
  return item?.kind === "user" && isRecord(item.input) && item.input[MID_TURN_INPUT_KEY] === true;
}

function append(state: TranscriptState, item: TranscriptItem): TranscriptState {
  return { ...state, items: [...state.items, item], openTextId: null, openThinkingId: null };
}

function addDelta(state: TranscriptState, id: string, kind: "text" | "thinking", delta: string): TranscriptState {
  const openId = kind === "text" ? state.openTextId : state.openThinkingId;
  if (openId) {
    return { ...state, items: state.items.map((item) =>
      item.id === openId ? { ...item, text: (item.text ?? "") + delta } : item) };
  }
  const next = append(state, { id, kind, text: delta });
  return { ...next, [kind === "text" ? "openTextId" : "openThinkingId"]: id };
}

// provider_retry (native turns only, H3.1f-2): the gateway's loop sends the request that just failed again, and
// the next attempt streams its answer from the start. During a request the loop streams only text and thinking
// (a tool call is sent once the response is complete), so what that request showed is the run of text and
// thinking items at the end of the transcript: it is taken back, or the answer would show twice. Anything before
// it (the user's message, tool cards, an earlier completed response) stays.
function dropFailedAttempt(state: TranscriptState): TranscriptState {
  let end = state.items.length;
  while (end > 0 && (state.items[end - 1]!.kind === "text" || state.items[end - 1]!.kind === "thinking")) end -= 1;
  if (end === state.items.length && !state.openTextId && !state.openThinkingId) return state;
  return { ...state, items: state.items.slice(0, end), openTextId: null, openThinkingId: null };
}

const ACCOUNT_SWITCH_REASONS: Record<string, string> = {
  quota_exhausted: tKey("kota doldu"), payment_required: tKey("ödeme gerekli"), auth: tKey("kimlik reddedildi"), rate_limited: tKey("hız sınırı"),
};

/** Plain-language reason of an account switch ("kota doldu"); "" when none is known. */
export function accountSwitchReason(errorClass: string | undefined): string {
  return errorClass ? tServer(ACCOUNT_SWITCH_REASONS[errorClass] ?? errorClass) : "";
}

// The notice of an account_switch without its own line.
function accountSwitchText(event: StreamEvent): string {
  const reason = event.error_class ? ACCOUNT_SWITCH_REASONS[event.error_class] ?? event.error_class : "";
  return `Hesap değişti: ${event.from_account ?? "?"} → ${event.to_account ?? "?"}${reason ? ` (${reason})` : ""}`;
}

const ACCOUNT_SWITCHED = "Hesap değişti";

// The gateway's account switch line: "Hesap değişti: <A> → <B>", with an optional "(<reason>)" at the end.
const ACCOUNT_SWITCH_LINE = /^Hesap değişti: \s*\S.*? → \s*[^\s(].*?(?:\s*\(([^()]*)\))?\s*$/;

/** The text of a notice that has no account fields (an older gateway or stored record). The gateway's account
 *  switch line names the accounts by id, so it becomes "Hesap değişti" plus its reason when that is a known one;
 *  any other notice is returned as it is. */
export function accountlessNoticeText(text: string): string {
  const match = ACCOUNT_SWITCH_LINE.exec(text);
  if (!match) return text;
  const reason = match[1];
  return reason && Object.values(ACCOUNT_SWITCH_REASONS).includes(reason) ? `${ACCOUNT_SWITCHED} (${reason})` : ACCOUNT_SWITCHED;
}

/** A notice, an error or the stopped line in the app's language. What is stored stays as it was written. */
export function shownNoticeText(text: string): string {
  const plain = accountlessNoticeText(text);
  const switched = /^Hesap değişti(?: \((.+)\))?$/.exec(plain);
  if (switched) return switched[1] ? `${t("Hesap değişti")} (${tServer(switched[1])})` : t("Hesap değişti");
  const http = /^(HTTP \d{3}): ([\s\S]+)$/.exec(plain);
  if (http) return `${http[1]}: ${tServer(http[2]!)}`;
  const plan = `${PLAN_MODE_ENTERED_TEXT}: `;
  return plain.startsWith(plan) ? `${tServer(PLAN_MODE_ENTERED_TEXT)}: ${plain.slice(plan.length)}` : tServer(plain);
}

// The structured part of an account switch notice, from the event or the stored item's input.
function accountSwitchFields(source: { from_account?: unknown; to_account?: unknown; error_class?: unknown }):
  Pick<TranscriptItem, "fromAccount" | "toAccount" | "errorClass"> {
  return {
    ...(nonEmpty(source.from_account) ? { fromAccount: source.from_account } : {}),
    ...(nonEmpty(source.to_account) ? { toAccount: source.to_account } : {}),
    ...(nonEmpty(source.error_class) ? { errorClass: source.error_class } : {}),
  };
}

// A notice's own fields (H7.3a), from the event or the stored item's input; what is missing or not a string is left
// out.
function noticeFields(source: { notice_id?: unknown; id?: unknown; title?: unknown; at?: unknown }, idKey: "notice_id" | "id"):
  Pick<TranscriptItem, "noticeId" | "title" | "at"> {
  const id = source[idKey];
  return {
    ...(nonEmpty(id) ? { noticeId: id } : {}),
    ...(nonEmpty(source.title) ? { title: source.title.trim() } : {}),
    ...(nonEmpty(source.at) ? { at: source.at } : {}),
  };
}

/** Who sent an automation's notice, ahead of its text ("Otomasyon: Sabah özeti"); "" for any other item. */
export function automationSourceLine({ source }: Pick<TranscriptItem, "source">): string {
  if (source?.kind !== "automation") return "";
  const name = oneLine(source.name, AUTOMATION_NAME_LIMIT);
  return name ? t("Otomasyon: {name}", { name }) : t("Otomasyon");
}

const AUTOMATION_NAME_LIMIT = 80;

// A stored notice's sender; a malformed one counts as none.
function automationSource(raw: unknown): Pick<TranscriptItem, "source"> {
  if (!isRecord(raw) || raw.kind !== "automation" || !tokenCount(raw.id) || raw.id === 0 || typeof raw.name !== "string") return {};
  return { source: { kind: "automation", id: raw.id, name: raw.name } };
}

// The fields of files handed to the person (H7.3c-1), from the event or the stored item's input.
function userFileFields(source: { file_id?: unknown; id?: unknown; caption?: unknown; at?: unknown }, idKey: "file_id" | "id"):
  Pick<TranscriptItem, "fileId" | "caption" | "at"> {
  const id = source[idKey];
  return {
    ...(nonEmpty(id) ? { fileId: id } : {}),
    ...(nonEmpty(source.caption) ? { caption: source.caption.trim() } : {}),
    ...(nonEmpty(source.at) ? { at: source.at } : {}),
  };
}

const kindOfMime = (mime: string): AttachmentMetadata["kind"] =>
  mime.startsWith("image/") ? "image" : mime.startsWith("audio/") ? "audio" : mime.startsWith("video/") ? "video"
    : mime.startsWith("application/pdf") ? "pdf" : "text";
const FILE_KINDS = new Set<unknown>(["image", "pdf", "text", "audio", "video"] satisfies AttachmentMetadata["kind"][]);

// A stored user_file item's attachments, under the same rules as sentFiles; a kind that is not one of the known ones
// is read from the type.
function storedFiles(raw: unknown): AttachmentMetadata[] {
  return entries(raw, (file) => {
    const { id, name, kind, mime, size } = file;
    if (!nonEmpty(id) || !nonEmpty(name) || !nonEmpty(mime) || !tokenCount(size)) return null;
    return { ...file, id, name, mime, size, kind: FILE_KINDS.has(kind) ? kind as AttachmentMetadata["kind"] : kindOfMime(mime) };
  });
}

// A user_file event's files as attachments: the kind comes from the type, as the gateway's store decides it. A file
// without an id, a name, a type or a size is left out, and so is one named twice. Also the shape of the journal
// item's `files`.
export function sentFiles(raw: unknown): AttachmentMetadata[] {
  const seen = new Set<string>();
  return entries(raw, (file) => {
    const { attachment_id: id, name, mime, size } = file;
    if (!nonEmpty(id) || !nonEmpty(name) || !nonEmpty(mime) || !tokenCount(size) || seen.has(id)) return null;
    seen.add(id);
    return { id, name, kind: kindOfMime(mime), mime, size };
  });
}

// What the gateway makes of an artifact (fix round 1): the shape of its id and of an attachment's, the numbers a version
// may have and the largest page (artifactIDPattern, validAttachmentID, ArtifactVersionsMax and ArtifactMaxBytes there).
const ARTIFACT_ID = /^art_[0-9a-f]{16}$/;
const ATTACHMENT_ID = /^[A-Za-z0-9_-]{32}$/;
const ARTIFACT_VERSIONS_MAX = 50;
const ARTIFACT_MAX_BYTES = 2 * 1024 * 1024;

const isArtifactPage = (id: unknown, size: unknown): boolean =>
  typeof id === "string" && ATTACHMENT_ID.test(id) && tokenCount(size) && size >= 1 && size <= ARTIFACT_MAX_BYTES;

// The fields of a page shown to the person (H7.3d-1), from the event or the stored item's input; what is missing or
// malformed is left out.
function artifactFields(source: { artifact_id?: unknown; publish_id?: unknown; id?: unknown; version?: unknown; title?: unknown; at?: unknown },
  idKey: "publish_id" | "id"): Pick<TranscriptItem, "artifactId" | "publishId" | "version" | "title" | "at"> {
  const id = source[idKey];
  return {
    ...(nonEmpty(id) ? { publishId: id } : {}),
    ...(typeof source.artifact_id === "string" && ARTIFACT_ID.test(source.artifact_id) ? { artifactId: source.artifact_id } : {}),
    ...(tokenCount(source.version) && source.version >= 1 && source.version <= ARTIFACT_VERSIONS_MAX ? { version: source.version } : {}),
    ...(nonEmpty(source.title) ? { title: source.title.trim() } : {}),
    ...(nonEmpty(source.at) ? { at: source.at } : {}),
  };
}

// The stored page a user_artifact event names, as an attachment; undefined when it names none. Its name is the one to
// save it under. The journal item has the same three fields.
export function artifactPage(source: { attachment_id?: unknown; title?: unknown; size?: unknown }): AttachmentMetadata | undefined {
  const { attachment_id: id, title, size } = source;
  if (!nonEmpty(id) || !nonEmpty(title) || !tokenCount(size) || !isArtifactPage(id, size)) return undefined;
  return { id, name: `${title.trim().replace(/[/\\:]/g, "_")}.html`, kind: "text", mime: "text/html", size };
}

// A stored user_artifact item's fields and page. Without a valid artifact and version the page is none: the item stays
// where it was with nothing to open.
function storedArtifact(input: unknown, attachments: unknown): Partial<TranscriptItem> {
  const fields = isRecord(input) ? artifactFields(input, "publish_id") : {};
  const page = fields.artifactId && fields.version ? storedFiles(attachments).filter((file) => isArtifactPage(file.id, file.size)).slice(0, 1) : [];
  return { attachments: page, ...fields };
}

// An error's structured fields, when the gateway sent them (H3.2c, L1). An error without code or error_class is a
// plain error: a stray account or a Go zero retry_at on it says nothing, so it stays as it always was.
function errorFieldsOfEvent(event: StreamEvent): LimitFields {
  if (!nonEmpty(event.code) && !nonEmpty(event.error_class)) return {};
  return limitFieldsFromSnake(event);
}

function errorFields(item: TranscriptItem): LimitFields {
  if (!item.code && !item.errorClass) return {};
  return {
    ...(item.code ? { code: item.code } : {}), ...(item.errorClass ? { errorClass: item.errorClass } : {}),
    ...(knownTime(item.retryAt) ? { retryAt: item.retryAt } : {}),
    ...(item.retrySource ? { retrySource: item.retrySource } : {}), ...(item.limitWindow ? { limitWindow: item.limitWindow } : {}),
    ...(item.account ? { account: item.account } : {}), ...(item.brand ? { brand: item.brand } : {}),
    ...(item.hasFallback !== undefined ? { hasFallback: item.hasFallback } : {}),
  };
}

function errorFieldsOfInput(input: unknown): LimitFields {
  const fields = limitFieldsFromSnake(input);
  return fields.code || fields.errorClass ? fields : {};
}

function failIncompleteImages(state: TranscriptState): TranscriptState {
  if (!state.items.some((item) => item.kind === "image" && item.completed === false)) return state;
  return { ...state, items: state.items.map((item) => item.kind === "image" && item.completed === false
    ? { ...item, completed: true, isError: true, text: tKey("Görsel oluşturulamadı.") }
    : item) };
}

function applyEvent(state: TranscriptState, id: string, event: StreamEvent): TranscriptState {
  if (event.type === "image_generation") {
    const existing = event.call_id
      ? [...state.items].reverse().find((item) => item.kind === "image" && item.callId === event.call_id)
      : undefined;
    const failed = event.status === "failed" || (event.status !== "in_progress" && !event.attachment);
    const image: TranscriptItem = {
      id: existing?.id ?? id,
      kind: "image",
      callId: event.call_id,
      completed: event.status !== "in_progress",
      isError: failed,
      text: failed ? event.message ?? tKey("Görsel oluşturulamadı.") : undefined,
      attachments: event.status === "completed" && event.attachment ? [event.attachment] : undefined,
    };
    if (!existing) return append(state, image);
    return { ...state, openTextId: null, openThinkingId: null,
      items: state.items.map((item) => item.id === existing.id ? image : item) };
  }
  if (event.type === "text" || event.type === "thinking") {
    return addDelta(state, id, event.type === "text" ? "text" : "thinking", event.delta ?? "");
  }
  if (event.type === "provider_retry") return dropFailedAttempt(state);
  // The failed request's output is already taken back by the provider_retry before it; the switch itself is a
  // one-line notice, kept with the chat like any other.
  if (event.type === "account_switch") {
    const fields = accountSwitchFields(event);
    const line = nonEmpty(event.message) ? event.message : accountSwitchText(event);
    return append(dropFailedAttempt(state), { id, kind: "fast_warning",
      text: fields.fromAccount || fields.toAccount ? line : accountlessNoticeText(line), ...fields });
  }
  if (event.type === "tool_use") {
    const tool = event.tool ?? "";
    return append(state, { id, kind: "tool", tool, callId: event.call_id, input: event.input });
  }
  if (event.type === "tool_result") {
    const tool = event.tool ?? "";
    const pending = [...state.items].reverse().find((item) => item.kind === "tool"
      && !item.completed && event.call_id && item.callId === event.call_id)
      ?? [...state.items].reverse().find((item) => item.kind === "tool"
        && !item.completed && item.tool === tool && (!event.call_id || !item.callId));
    if (!pending) return append(state, { id, kind: "tool", tool, callId: event.call_id,
      output: event.output ?? "", completed: true, isError: event.is_error, code: event.code });
    return { ...state, openTextId: null, openThinkingId: null,
      items: state.items.map((item) => item.id === pending.id
        ? { ...item, output: event.output ?? "", completed: true, isError: event.is_error, code: event.code } : item) };
  }
  if (event.type === "approval.decided") {
    return transcriptReducer(state, { type: "approval", approvalId: event.approval_id ?? "", decision: event.decision, mode: event.mode,
      ...(event.decision === "answered" && event.answers ? { answers: event.answers } : {}) });
  }
  if (event.type === "approval_request") {
    // A question delivered twice (replay, a second stream) is still one card.
    if ((event.kind === "question" || event.kind === "plugin_install") && nonEmpty(event.approval_id)
      && state.items.some((item) => item.approvalId === event.approval_id)) return state;
    return append(state, { id, kind: "approval", approvalId: event.approval_id, callId: event.call_id,
      tool: event.tool, input: event.input, risk: event.risk,
      summary: event.summary, signatures: event.signatures, onceOnly: event.once_only,
      ...approvalPartFields(event) });
  }
  if (event.type === "user_message") {
    // Keyed by the client's own id, so a replay or a recovery that sees the event again adds nothing.
    const itemId = nonEmpty(event.input_id) ? event.input_id : id;
    if (state.items.some((item) => item.id === itemId)) return state;
    return append(state, { id: itemId, kind: "user", text: event.delta ?? "", input: { [MID_TURN_INPUT_KEY]: true } });
  }
  if (event.type === "waiting_account") return append(state, { id, kind: "waiting_account",
    brand: event.brand, retryAt: event.retry_at,
    ...(nonEmpty(event.account) ? { account: event.account } : {}),
    ...(nonEmpty(event.retry_source) ? { retrySource: event.retry_source } : {}) });
  // Client-side marker for a stop the user asked for. It is not a failure, so it is not an "error" item.
  if (event.type === "user_stopped") return append(failIncompleteImages(state), { id, kind: "stopped", text: USER_STOPPED_TEXT });
  // The gateway reports the aborted request back as an error ("context canceled"). Directly after the user's
  // own stop marker that error is the stop's fallout, not a failure; no message matching is involved.
  if (event.type === "error" && state.items.at(-1)?.kind === "stopped") return state;
  if (event.type === "error") return append(failIncompleteImages(state), {
    id, kind: "error", text: event.message ?? tKey("Bilinmeyen hata"), ...errorFieldsOfEvent(event),
  });
  if (event.type === "fast_mode_warning") return append(state, { id, kind: "fast_warning", text: event.message ?? "" });
  // The gateway's own one-line notice (H3.6h), shown like the other notice lines.
  if (event.type === "notice") return nonEmpty(event.message) ? append(state, { id, kind: "fast_warning", text: event.message }) : state;
  // The model entered plan mode (H5.1f): a notice line like the others, with its reason when it gave one.
  if (event.type === "plan_mode") return planModeOfEvent(event) === true ? append(state, { id, kind: "fast_warning",
    text: nonEmpty(event.message) ? `${PLAN_MODE_ENTERED_TEXT}: ${event.message.trim()}` : PLAN_MODE_ENTERED_TEXT }) : state;
  // The chat's goal changed (H7.1c): the gateway's own line, the one its journal keeps.
  if (event.type === "goal") return nonEmpty(event.message) ? append(state, { id, kind: "fast_warning", text: event.message.trim() }) : state;
  // The model's notice to the person (H7.3a): an item of its own. One delivered twice (replay, a second stream) is
  // still one item; one without a message adds nothing.
  if (event.type === "user_notice") {
    if (!nonEmpty(event.message)) return state;
    if (nonEmpty(event.id) && state.items.some((item) => item.kind === "user_notice" && item.noticeId === event.id)) return state;
    return append(state, { id, kind: "user_notice", text: event.message.trim(), ...noticeFields(event, "id") });
  }
  // Files the model handed to the person (H7.3c-1): an item of its own, once however often it is delivered; one with
  // no readable file adds nothing.
  if (event.type === "user_file") {
    const attachments = sentFiles(event.files);
    if (attachments.length === 0) return state;
    if (nonEmpty(event.id) && state.items.some((item) => item.kind === "user_file" && item.fileId === event.id)) return state;
    return append(state, { id, kind: "user_file", attachments, ...userFileFields(event, "id") });
  }
  // A page the model shows the person (H7.3d-1): an item of its own, once however often it is delivered; one that does
  // not name a version of an artifact and its page adds nothing.
  if (event.type === "user_artifact") {
    const page = artifactPage(event);
    const fields = artifactFields(event, "id");
    if (!page || !fields.artifactId || !fields.version) return state;
    if (fields.publishId && state.items.some((item) => item.kind === "user_artifact" && item.publishId === fields.publishId)) return state;
    return append(state, { id, kind: "user_artifact", attachments: [page], ...fields });
  }
  // Compaction in progress is session state (the composer shows it), not a transcript item.
  if (event.type === "compacting") return state;
  if (event.type === "compact") return append(state, { id, kind: "compact", ...compactFields({
    compact_trigger: event.compact_trigger, pre_tokens: event.pre_tokens, post_tokens: event.post_tokens,
    compact_model: event.compact_model, compact_fallback: event.compact_fallback }) });
  if (event.type === "done") return append(failIncompleteImages(state), {
    id, kind: "done", costUsd: event.cost_usd ?? null,
    inputTokens: event.input_tokens, outputTokens: event.output_tokens,
    ...(event.context_tokens !== undefined ? { contextTokens: event.context_tokens } : {}),
    ...(event.context_window !== undefined ? { contextWindow: event.context_window } : {}),
    ...withBreakdown(event.context_breakdown),
    ...withForkAnchor(event.fork_anchor),
  });
  return state;
}

export function transcriptReducer(state: TranscriptState, action: Action): TranscriptState {
  if (action.type === "reset") return { ...emptyTranscript, items: action.items };
  if (action.type === "user") return append(state, { id: action.id, kind: action.kind ?? "user",
    text: action.text, input: action.input, attachments: action.attachments });
  if (action.type === "event") return applyEvent(state, action.id, action.event);
  return { ...state, items: state.items.map((item) => item.approvalId === action.approvalId
    ? { ...item, decision: action.decision, approvalError: action.error, ...(action.mode ? { mode: action.mode } : {}),
      ...(action.answers ? { answers: action.answers } : {}) } : item) };
}

// Approval addresses are live gateway state and cannot be restored from the message schema.
export function toWire(items: TranscriptItem[]): WireItem[] {
  return items.filter((item) => item.kind !== "approval" && item.kind !== "waiting_account").map((item) => ({
    id: item.id, kind: item.kind, text: item.text ?? null, tool: item.tool ?? null,
    input: wireInput(item), output: item.output ?? null, is_error: item.isError ?? null,
    cost_usd: item.costUsd ?? null, input_tokens: item.inputTokens ?? null,
    output_tokens: item.outputTokens ?? null,
    ...(item.attachments?.length ? { attachments: item.attachments } : {}),
  }));
}

export function fromWire(items: WireItem[]): TranscriptItem[] {
  return items.map((item) => {
    const interruptedImage = item.kind === "image" && !(item.attachments?.some((attachment) => attachment.kind === "image") ?? false);
    const legacyStop = item.kind === "error" && item.text === LEGACY_STOPPED_TEXT;
    if (legacyStop) return { id: item.id ?? crypto.randomUUID(), kind: "stopped" as ItemKind, text: USER_STOPPED_TEXT };
    // Stored rows are unchecked JSON. A malformed notice, file delivery or page is emptied, not dropped: clients save from the
    // number of items they loaded, so a missing one would shift what they write.
    if (item.kind === "user_notice") return { id: nonEmpty(item.id) ? item.id : crypto.randomUUID(), kind: "user_notice" as ItemKind,
      text: typeof item.text === "string" ? item.text : "", input: item.input,
      ...(isRecord(item.input) ? { ...noticeFields(item.input, "notice_id"), ...automationSource(item.input.source) } : {}) };
    if (item.kind === "user_file") return { id: nonEmpty(item.id) ? item.id : crypto.randomUUID(), kind: "user_file" as ItemKind,
      input: item.input, attachments: storedFiles(item.attachments),
      ...(isRecord(item.input) ? userFileFields(item.input, "file_id") : {}) };
    if (item.kind === "user_artifact") return { id: nonEmpty(item.id) ? item.id : crypto.randomUUID(), kind: "user_artifact" as ItemKind,
      input: item.input, ...storedArtifact(item.input, item.attachments) };
    return { id: item.id ?? crypto.randomUUID(), kind: item.kind as ItemKind,
      text: interruptedImage ? item.text ?? tKey("Görsel oluşturulamadı.") : item.text ?? undefined,
      tool: item.tool ?? undefined, input: item.input,
      attachments: item.attachments ?? undefined,
      output: item.output ?? undefined, isError: interruptedImage ? true : item.is_error ?? undefined,
      // An automation's accepted result, written by the backend as a text row that names its source (H7.2d).
      ...(item.kind === "text" && isRecord(item.input) ? automationSource(item.input.source) : {}),
      ...(item.kind === "tool" ? { completed: item.output != null || item.is_error != null } : {}),
      ...(item.kind === "image" ? { completed: true } : {}),
      costUsd: item.cost_usd, inputTokens: item.input_tokens ?? undefined,
      outputTokens: item.output_tokens ?? undefined,
      ...(item.kind === "done" ? contextFromInput(item.input) : {}),
      ...(item.kind === "compact" ? compactFields(item.input) : {}),
      ...(item.kind === "error" ? errorFieldsOfInput(item.input) : {}),
      ...(item.kind === "fast_warning" && isRecord(item.input) ? accountSwitchFields(item.input) : {}) };
  });
}
