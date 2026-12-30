import { toolActivity, type ActivityKind } from "@/lib/tool-activity";
import { LINE_ENDING_MARK, splitLinesWithEndings, type LineEnding } from "@/lib/text-lines";
import { compactLabel } from "@/lib/context-usage";
import { filesystemPermission, permissionLabel } from "@/lib/permission-label";
import { agentFor, isSearchWorkerAgent, rawBrandForAgent } from "@/lib/brand-agent";
import { commandResultFailed, commandResultLabel, describeCommandResult } from "@/lib/command-result";
import { PlanApprovalCard } from "@/components/app/plan-approval-card";
import { QuestionCard, QuestionToolPanel } from "@/components/app/question-card";
import { isQuestionApproval } from "@amadeus/chat-core/question";
import { approvalPartRows, approvalSummaryWithoutParts, visibleText } from "@amadeus/chat-core/approval-parts";
import { PluginInstallRequestCard, PluginInstallToolPanel } from "@/components/app/plugin-install-request-card";
import { isPluginInstallApproval, isPluginInstallTool } from "@amadeus/chat-core/plugin-install-request";
import { PluginRequestAgentContext } from "@/lib/plugin-install-request";
import { automationSourceLine } from "@amadeus/chat-core/transcript";
import { exploreDetailLines, isExploreTool } from "@amadeus/chat-core/explore-activity";
import { isWorkflowTool, workflowDetailLines } from "@amadeus/chat-core/workflow-activity";
import { autoResumeKindOf, isWakeupTurn, limitKindLabel, usageLimitOf, usageLimitTitle } from "@/lib/usage-limit";
import { mailApproval } from "@/lib/mail-approval";
import { planApprovalOf } from "@/lib/plan-approval";
import { useAccountLabels } from "@/hooks/use-account-labels";
import { providerName } from "@/lib/provider-usage";
import { useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { openAndCopyLink } from "@/lib/open-link";
import { MessageResponse } from "@/components/ai-elements/message";
import { ResponseMarkdown, ResponseSourcesProvider } from "@/components/app/response-markdown";
import StreamingText, { type StreamingAction, type StreamingContext, type StreamingSource } from "@/components/beautiful-ui/streaming-text";
import ContextCards, { type ContextChunk } from "@/components/beautiful-ui/context-cards";
import { extractContextChunks, type TranscriptContextChunk } from "@/lib/context-chunks";
import LoadingState from "@/components/beautiful-ui/loading-state";
import { turnWorkingLabel } from "@/lib/turn-working";
import { BeautifulUI } from "@/components/beautiful-ui/scope";
import ToolChips, {
  ToolDiffChips,
  type ToolDiff,
  type ToolDiffLine,
  type ToolStep,
  type ToolStepIcon,
  type ToolStepStatus,
} from "@/components/beautiful-ui/tool-chips";
import TaskRows, { type TaskRow } from "@/components/beautiful-ui/task-rows";
import { excerptDiffRows } from "@/lib/diff-rows";
import type { CodePiece } from "@/components/beautiful-ui/code-block";
import {
  Task,
  TaskContent,
  TaskTrigger,
} from "@/components/ai-elements/task";
import {
  Terminal,
  TerminalContent,
} from "@/components/ai-elements/terminal";
import type { DashboardSkill } from "@/lib/api";
import { parseLeadingSkills } from "@/lib/chat-skills";
import {
  Confirmation,
  ConfirmationAction,
  ConfirmationActions,
  ConfirmationTitle,
} from "@/components/ai-elements/confirmation";
import {
  AgentAvatar,
} from "@/components/app/agent-avatar";
import {
  AntigravityLogoIcon,
  ClaudeLogoIcon,
  CodexBrandLogoIcon,
  OllamaLogoIcon,
} from "@/components/app/icons";
import type { Agent } from "@/lib/api";
import { shownNoticeText, accountSwitchReason, isMidTurnUser, type ApprovalChoice, type ApprovalDecision, type TranscriptItem } from "@/lib/transcript";
import {
  segmentToolRuns,
  toolGroupLabel,
  toolGroupStats,
} from "@/lib/tool-grouping";
import { retryMessagePayload } from "@/lib/attachment-state.mjs";
import type { AttachmentMetadata } from "@/lib/attachment-state.mjs";
import { MessageAttachments } from "@/components/app/attachment-views";
import { GeneratedImage } from "@/components/app/generated-image";
import type { ToolUIPart } from "ai";
import {
  Check,
  ChevronDown,
  ClipboardList,
  Copy,
  FileText,
  GitBranch,
  Bell,
  MessageSquare,
  NotebookText,
  Pencil,
  X,
} from "@/components/icons";
import { locale, t, tServer } from "@amadeus/chat-core/i18n";

export interface TranscriptTurn {
  user?: TranscriptItem;
  items: TranscriptItem[];
}

export interface AssistantIdentity {
  brand?: string;
  agent?: Agent;
  label: string;
}

export interface TranscriptSource {
  url: string;
  host: string;
  title?: string;
}

// A mid-turn user message (N41) stays inside the turn it was given to: it opens no turn, so it gets no edit,
// branch or retry action (a branch anchor cannot cover half a turn) and no rail entry.
export function groupTranscriptItems(items: TranscriptItem[]): TranscriptTurn[] {
  const turns: TranscriptTurn[] = [];
  for (const item of items) {
    if ((item.kind === "user" && !isMidTurnUser(item)) || item.kind === "room_update") {
      turns.push({ user: item, items: [] });
      continue;
    }
    const current = turns.at(-1);
    if (current) current.items.push(item);
    else turns.push({ items: [item] });
  }
  return turns;
}

type DiffOperation = { kind: "context" | "removed" | "added"; text: string };

const MAX_LCS_CELLS = 250_000;
const MAX_RENDERED_DIFF_LINES = 400;
export const MAX_RENDERED_PREVIEW_LINE_CHARACTERS = 2_000;
export const MAX_RENDERED_PREVIEW_CHARACTERS = 64_000;
const RENDERED_PREVIEW_HIDDEN_NOTICE = t("… kalan içerik gizlendi");
const REPLACE_ALL_NOTICE = t("Tüm eşleşmeler değiştirildi (replace_all)");

function lcsLineDiff(oldLines: string[], newLines: string[]): DiffOperation[] {
  const lengths = Array.from({ length: oldLines.length + 1 }, () => new Uint32Array(newLines.length + 1));
  for (let oldIndex = oldLines.length - 1; oldIndex >= 0; oldIndex -= 1) {
    for (let newIndex = newLines.length - 1; newIndex >= 0; newIndex -= 1) {
      lengths[oldIndex]![newIndex] = oldLines[oldIndex] === newLines[newIndex]
        ? lengths[oldIndex + 1]![newIndex + 1]! + 1
        : Math.max(lengths[oldIndex + 1]![newIndex]!, lengths[oldIndex]![newIndex + 1]!);
    }
  }

  const operations: DiffOperation[] = [];
  let oldIndex = 0;
  let newIndex = 0;
  while (oldIndex < oldLines.length || newIndex < newLines.length) {
    if (oldIndex < oldLines.length && newIndex < newLines.length
      && oldLines[oldIndex] === newLines[newIndex]) {
      operations.push({ kind: "context", text: oldLines[oldIndex]! });
      oldIndex += 1;
      newIndex += 1;
    } else if (newIndex < newLines.length && (oldIndex === oldLines.length
      || lengths[oldIndex]![newIndex + 1]! > lengths[oldIndex + 1]![newIndex]!)) {
      operations.push({ kind: "added", text: newLines[newIndex]! });
      newIndex += 1;
    } else {
      operations.push({ kind: "removed", text: oldLines[oldIndex]! });
      oldIndex += 1;
    }
  }
  return operations;
}

function appendDiffOperations(result: string[], operations: DiffOperation[], start: number, end: number): void {
  for (let index = start; index <= end; index += 1) {
    const operation = operations[index]!;
    const marker = operation.kind === "context" ? "  " : operation.kind === "removed" ? "- " : "+ ";
    result.push(`${marker}${operation.text}`);
  }
}

function collapseDiffContext(operations: DiffOperation[]): string[] {
  if (!operations.some((operation) => operation.kind !== "context")) return [];
  const hunks: Array<{ start: number; end: number }> = [];
  let index = 0;
  while (index < operations.length) {
    if (operations[index]!.kind === "context") {
      index += 1;
      continue;
    }
    const changeStart = index;
    while (index + 1 < operations.length && operations[index + 1]!.kind !== "context") index += 1;
    const changeEnd = index;
    let start = changeStart;
    let before = 0;
    while (start > 0 && before < 2 && operations[start - 1]!.kind === "context") {
      start -= 1;
      before += 1;
    }
    let end = changeEnd;
    let after = 0;
    while (end + 1 < operations.length && after < 2 && operations[end + 1]!.kind === "context") {
      end += 1;
      after += 1;
    }
    const previous = hunks.at(-1);
    if (previous && start <= previous.end + 1) previous.end = Math.max(previous.end, end);
    else hunks.push({ start, end });
    index += 1;
  }

  const result: string[] = [];
  let cursor = 0;
  for (const hunk of hunks) {
    if (hunk.start > cursor) result.push("  …");
    appendDiffOperations(result, operations, hunk.start, hunk.end);
    cursor = hunk.end + 1;
  }
  if (cursor < operations.length) result.push("  …");
  return result;
}

// Lines compared with their ending ("\n", "\r\n", a lone "\r"), so a CRLF ↔ LF change is still a change. A side's
// unterminated last line takes that side's (or else the other side's) ending, so appending a line is not also a
// change of the old last line; the empty piece after a final line break stays empty on both sides.
function endedLineKeys(text: string, fallback: LineEnding): string[] {
  if (text === "") return [];
  const lines = splitLinesWithEndings(text);
  return lines.map((line) => line.text + (line.eol || (line.text === "" ? "" : fallback)));
}

function lastEnding(text: string): LineEnding | undefined {
  return splitLinesWithEndings(text).map((line) => line.eol).filter(Boolean).at(-1);
}

export function createLineDiff(oldText: string, newText: string): string[] {
  const oldEnding = lastEnding(oldText);
  const newEnding = lastEnding(newText);
  const oldLines = endedLineKeys(oldText, oldEnding ?? newEnding ?? "\n");
  const newLines = endedLineKeys(newText, newEnding ?? oldEnding ?? "\n");
  // Endings are shown (as ␍␊ / ␊ / ␍ after the changed lines) only when the two sides do not all use the same one;
  // otherwise a change of endings alone would look like identical removed and added lines.
  const endings = new Set([...oldLines, ...newLines].flatMap((key) => /[\r\n]+$/.exec(key)?.[0] ?? []));
  const markEndings = endings.size > 1;
  const display = (operation: DiffOperation): DiffOperation => {
    const ending = (/[\r\n]+$/.exec(operation.text)?.[0] ?? "") as LineEnding;
    const text = operation.text.slice(0, operation.text.length - ending.length);
    return { kind: operation.kind,
      text: markEndings && operation.kind !== "context" ? text + LINE_ENDING_MARK[ending] : text };
  };
  return collapseDiffContext(lineDiffOperations(oldLines, newLines).map(display));
}

function lineDiffOperations(oldLines: string[], newLines: string[]): DiffOperation[] {
  let prefix = 0;
  while (prefix < oldLines.length && prefix < newLines.length
    && oldLines[prefix] === newLines[prefix]) prefix += 1;
  let suffix = 0;
  while (suffix < oldLines.length - prefix && suffix < newLines.length - prefix
    && oldLines[oldLines.length - 1 - suffix] === newLines[newLines.length - 1 - suffix]) suffix += 1;
  const oldMiddle = oldLines.slice(prefix, oldLines.length - suffix);
  const newMiddle = newLines.slice(prefix, newLines.length - suffix);
  // Keep runtime and memory bounded for large middle sections instead of allocating a quadratic LCS table.
  let middle: DiffOperation[];
  if (oldMiddle.length === 0) {
    middle = newMiddle.map((text) => ({ kind: "added", text }));
  } else if (newMiddle.length === 0) {
    middle = oldMiddle.map((text) => ({ kind: "removed", text }));
  } else if ((oldMiddle.length + 1) * (newMiddle.length + 1) > MAX_LCS_CELLS) {
    middle = [...oldMiddle.map((text) => ({ kind: "removed" as const, text })),
      ...newMiddle.map((text) => ({ kind: "added" as const, text }))];
  } else {
    middle = lcsLineDiff(oldMiddle, newMiddle);
  }
  const operations: DiffOperation[] = [
    ...oldLines.slice(0, prefix).map((text) => ({ kind: "context" as const, text })),
    ...middle,
    ...oldLines.slice(oldLines.length - suffix).map((text) => ({ kind: "context" as const, text })),
  ];
  return operations;
}

export function truncateLineDiff(lines: string[]): string[] {
  if (lines.length <= MAX_RENDERED_DIFF_LINES) return lines;
  const removedCount = lines.filter((line) => line.startsWith("- ")).length;
  const addedCount = lines.filter((line) => line.startsWith("+ ") || line === REPLACE_ALL_NOTICE).length;
  if (removedCount === 0 && addedCount === 0) {
    const visibleLineCount = MAX_RENDERED_DIFF_LINES - 1;
    return [...lines.slice(0, visibleLineCount), t("… {linesLength} satır daha", { linesLength: lines.length - visibleLineCount })];
  }

  const limits = changedLineLimits(removedCount, addedCount);
  const removedRemaining = removedCount - limits.removed;
  const addedRemaining = addedCount - limits.added;
  const changeNotices = Number(removedRemaining > 0) + Number(addedRemaining > 0);
  const contextLines = lines.filter((line) => !line.startsWith("- ")
    && !line.startsWith("+ ") && line !== REPLACE_ALL_NOTICE);
  const contextCapacity = MAX_RENDERED_DIFF_LINES - limits.removed - limits.added - changeNotices;
  const contextLimit = contextLines.length > contextCapacity && contextCapacity > 0
    ? contextCapacity - 1 : contextCapacity;
  const contextRemaining = Math.max(0, contextLines.length - contextLimit);
  return renderTruncatedDiff(lines, limits, removedRemaining, addedRemaining, contextLimit, contextRemaining);
}

function changedLineLimits(removedCount: number, addedCount: number): { removed: number; added: number } {
  if (removedCount + addedCount <= MAX_RENDERED_DIFF_LINES) {
    return { removed: removedCount, added: addedCount };
  }
  if (removedCount === 0) return { removed: 0, added: MAX_RENDERED_DIFF_LINES - 1 };
  if (addedCount === 0) return { removed: MAX_RENDERED_DIFF_LINES - 1, added: 0 };

  const oneNoticeCapacity = MAX_RENDERED_DIFF_LINES - 1;
  if (removedCount <= Math.floor(oneNoticeCapacity / 2)) {
    return { removed: removedCount, added: Math.min(addedCount, oneNoticeCapacity - removedCount) };
  }
  if (addedCount <= Math.ceil(oneNoticeCapacity / 2)) {
    return { removed: Math.min(removedCount, oneNoticeCapacity - addedCount), added: addedCount };
  }
  const eachLimit = Math.floor((MAX_RENDERED_DIFF_LINES - 2) / 2);
  return { removed: eachLimit, added: eachLimit };
}

function renderTruncatedDiff(
  lines: string[], limits: { removed: number; added: number }, removedRemaining: number,
  addedRemaining: number, contextLimit: number, contextRemaining: number,
): string[] {
  const kept = { removed: 0, added: 0, context: 0 };
  const lastKept = { removed: -1, added: -1, context: -1 };
  lines.forEach((line, index) => {
    const group = line.startsWith("- ") ? "removed"
      : line.startsWith("+ ") || line === REPLACE_ALL_NOTICE ? "added" : "context";
    const limit = group === "removed" ? limits.removed : group === "added" ? limits.added : contextLimit;
    if (kept[group] < limit) {
      kept[group] += 1;
      lastKept[group] = index;
    }
  });

  const result: string[] = [];
  const emitted = { removed: 0, added: 0, context: 0 };
  lines.forEach((line, index) => {
    const group = line.startsWith("- ") ? "removed"
      : line.startsWith("+ ") || line === REPLACE_ALL_NOTICE ? "added" : "context";
    if (emitted[group] >= kept[group]) return;
    emitted[group] += 1;
    result.push(line);
    if (index === lastKept[group]) {
      const remaining = group === "removed" ? removedRemaining : group === "added" ? addedRemaining : contextRemaining;
      if (remaining > 0) result.push(group === "context"
        ? t("  … {remaining} satır daha", { remaining }) : t("… {remaining} satır daha", { remaining }));
    }
  });
  return result;
}

function truncateTextAtCharacterLimit(text: string, limit: number): string {
  if (text.length <= limit) return text;
  if (limit <= 0) return "";
  const suffix = "…";
  let prefixLength = Math.max(0, limit - suffix.length);
  if (prefixLength > 0 && prefixLength < text.length) {
    const lastUnit = text.charCodeAt(prefixLength - 1);
    const nextUnit = text.charCodeAt(prefixLength);
    if (lastUnit >= 0xd800 && lastUnit <= 0xdbff && nextUnit >= 0xdc00 && nextUnit <= 0xdfff) {
      prefixLength -= 1;
    }
  }
  return `${text.slice(0, prefixLength)}${suffix}`;
}

export function truncateRenderedPreviewLines(lines: string[]): { lines: string[]; hidden: boolean } {
  let lineTruncated = false;
  const lineLimited = lines.map((line) => {
    if (line.length <= MAX_RENDERED_PREVIEW_LINE_CHARACTERS) return line;
    lineTruncated = true;
    return truncateTextAtCharacterLimit(line, MAX_RENDERED_PREVIEW_LINE_CHARACTERS);
  });
  const totalCharacters = lineLimited.reduce((total, line) => total + line.length, 0);
  if (!lineTruncated && totalCharacters <= MAX_RENDERED_PREVIEW_CHARACTERS) {
    return { lines: lineLimited, hidden: false };
  }

  const contentLimit = MAX_RENDERED_PREVIEW_CHARACTERS - RENDERED_PREVIEW_HIDDEN_NOTICE.length;
  let remainingCharacters = contentLimit;
  const boundedLines: string[] = [];
  for (const line of lineLimited) {
    if (remainingCharacters <= 0) break;
    if (line.length <= remainingCharacters) {
      boundedLines.push(line);
      remainingCharacters -= line.length;
      continue;
    }
    boundedLines.push(truncateTextAtCharacterLimit(line, remainingCharacters));
    break;
  }
  return { lines: boundedLines, hidden: true };
}

export function formatTokenCount(inputTokens?: number, outputTokens?: number): string | null {
  if (inputTokens === undefined && outputTokens === undefined) return null;
  const total = (inputTokens ?? 0) + (outputTokens ?? 0);
  return total >= 1000 ? `${(total / 1000).toLocaleString(locale(), { maximumFractionDigits: 1 })}K` : total.toLocaleString(locale());
}

const MAX_TOOL_OUTPUT_CHARACTERS = 16_000;
const MAX_BASH_TERMINAL_LINES = 400;
const MAX_BASH_TERMINAL_BYTES = 64 * 1024;
const TERMINAL_NOTICE_BYTE_RESERVE = 64;

export function truncateToolOutput(output: string, limit = 40): { text: string; remaining: number } {
  const lines = output.split(/\r\n|\n|\r/);
  const remaining = Math.max(0, lines.length - limit);
  const lineLimitedText = remaining > 0
    ? t("{lines}\n… {remaining} satır daha", { lines: lines.slice(0, limit).join("\n"), remaining })
    : output;
  if (lineLimitedText.length <= MAX_TOOL_OUTPUT_CHARACTERS) {
    return { text: lineLimitedText, remaining };
  }

  const notice = t("\n… karakter sınırında kesildi");
  let prefixLength = MAX_TOOL_OUTPUT_CHARACTERS - notice.length;
  if (prefixLength > 0 && prefixLength < lineLimitedText.length) {
    const lastUnit = lineLimitedText.charCodeAt(prefixLength - 1);
    const nextUnit = lineLimitedText.charCodeAt(prefixLength);
    if (lastUnit >= 0xd800 && lastUnit <= 0xdbff && nextUnit >= 0xdc00 && nextUnit <= 0xdfff) {
      prefixLength -= 1;
    }
  }
  return { text: `${lineLimitedText.slice(0, prefixLength)}${notice}`, remaining };
}

function startOfLastUtf8Bytes(output: string, byteLimit: number): number {
  let index = output.length;
  let bytes = 0;
  while (index > 0) {
    let codePointIndex = index - 1;
    let codePoint = output.charCodeAt(codePointIndex);
    if (codePoint >= 0xdc00 && codePoint <= 0xdfff && codePointIndex > 0) {
      const highSurrogate = output.charCodeAt(codePointIndex - 1);
      if (highSurrogate >= 0xd800 && highSurrogate <= 0xdbff) {
        codePointIndex -= 1;
        codePoint = 0x10000 + ((highSurrogate - 0xd800) << 10) + (codePoint - 0xdc00);
      }
    }

    const codePointBytes = codePoint <= 0x7f ? 1 : codePoint <= 0x7ff ? 2 : codePoint <= 0xffff ? 3 : 4;
    if (bytes + codePointBytes > byteLimit) break;
    bytes += codePointBytes;
    index = codePointIndex;
  }

  if (index > 0 && output[index] === "\n" && output[index - 1] === "\r") index -= 1;
  return index;
}

function startOfLastLines(output: string, lineLimit: number, minimumStart: number): number {
  let lineBreaks = 0;
  for (let index = output.length - 1; index >= minimumStart; index -= 1) {
    const code = output.charCodeAt(index);
    if (code === 10 || code === 13) {
      lineBreaks += 1;
      if (lineBreaks === lineLimit) return index + 1;
      if (code === 10 && index > minimumStart && output.charCodeAt(index - 1) === 13) index -= 1;
    }
  }
  return minimumStart;
}

function hiddenLineCount(output: string, start: number): number {
  if (start === 0) return 0;
  let lineBreaks = 0;
  for (let index = 0; index < start; index += 1) {
    const code = output.charCodeAt(index);
    if (code === 13) {
      lineBreaks += 1;
      if (index + 1 < start && output.charCodeAt(index + 1) === 10) index += 1;
    } else if (code === 10) {
      lineBreaks += 1;
    }
  }
  const startsAtLineBoundary = output.charCodeAt(start - 1) === 10 || output.charCodeAt(start - 1) === 13;
  return lineBreaks + (startsAtLineBoundary ? 0 : 1);
}

export function trimTerminalOutput(output: string): string {
  const contentByteLimit = MAX_BASH_TERMINAL_BYTES - TERMINAL_NOTICE_BYTE_RESERVE;
  const byteStart = startOfLastUtf8Bytes(output, contentByteLimit);
  const contentLineLimit = MAX_BASH_TERMINAL_LINES - 1;
  const start = startOfLastLines(output, contentLineLimit, byteStart);
  if (start === 0) return output;

  const notice = t("… ilk {hiddenLineCount} satır gizlendi\n", { hiddenLineCount: hiddenLineCount(output, start) });
  return `${notice}${output.slice(start)}`;
}

function asRecord(value: unknown): Record<string, unknown> | null {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? value as Record<string, unknown> : null;
}

const TOOL_NAME_ALIASES: Record<string, string> = {
  write_file: "write",
  edit_file: "edit",
  web_fetch: "webfetch",
  web_search: "websearch",
  todo_write: "todowrite",
};

function toolSuffix(item: TranscriptItem): string {
  const suffix = (item.tool ?? "").toLocaleLowerCase("en-US").split("__").at(-1) ?? "";
  return TOOL_NAME_ALIASES[suffix] ?? suffix;
}

function isNamedTool(item: TranscriptItem, ...names: string[]): boolean {
  return names.includes(toolSuffix(item));
}

function validHttpUrl(value: unknown): string | null {
  if (typeof value !== "string") return null;
  try {
    const url = new URL(value.trim());
    return url.protocol === "http:" || url.protocol === "https:" ? url.href : null;
  } catch {
    return null;
  }
}

function titleFromFetchedOutput(output?: string): string | undefined {
  if (!output) return undefined;
  try {
    const parsed = JSON.parse(output) as Record<string, unknown>;
    if (typeof parsed.title === "string" && parsed.title.trim()) return parsed.title.trim();
  } catch {
    // WebFetch often returns page text rather than a JSON object.
  }
  const htmlTitle = output.match(/<title[^>]*>([^<]+)<\/title>/i)?.[1]?.trim();
  if (htmlTitle) return htmlTitle;
  return output.match(/^#\s+(.+)$/m)?.[1]?.trim();
}

function linksFromSearchOutput(output: string): Array<{ url: string; title?: string }> {
  try {
    const structured = searchEntriesFromValue(JSON.parse(output) as unknown);
    if (structured.length > 0) return structured;
  } catch {
    // WebSearch commonly returns markdown or plain text instead of JSON.
  }
  const links: Array<{ url: string; title?: string }> = [];
  const pattern = /\[([^\]]+)\]\((https?:\/\/[^\s)]+)(?:\s+["'][^"']*["'])?\)|https?:\/\/[^\s<>"'`)\]]+/g;
  for (const match of output.matchAll(pattern)) {
    const rawUrl = match[2] ?? match[0];
    const url = validHttpUrl(rawUrl.replace(/[.,;!?]+$/u, ""));
    if (url) links.push({ url, ...(match[1] ? { title: match[1].trim() } : {}) });
  }
  return links;
}

function searchEntriesFromValue(value: unknown): Array<{ url: string; title?: string }> {
  if (Array.isArray(value)) return value.flatMap(searchEntriesFromValue);
  const record = asRecord(value);
  if (!record) return [];
  const url = validHttpUrl(record.url ?? record.link);
  if (url) {
    const title = typeof record.title === "string" ? record.title.trim()
      : typeof record.name === "string" ? record.name.trim() : "";
    return [{ url, ...(title ? { title } : {}) }];
  }
  return Object.values(record).flatMap(searchEntriesFromValue);
}

export function extractSources(items: TranscriptItem[]): TranscriptSource[] {
  const sources: TranscriptSource[] = [];
  const byUrl = new Map<string, TranscriptSource>();
  const searchUrls = new Set<string>();
  for (const item of items) {
    if (item.kind !== "tool" || !item.completed || item.isError) continue;
    const candidates = isNamedTool(item, "webfetch")
      ? [{ url: validHttpUrl(asRecord(item.input)?.url), title: titleFromFetchedOutput(item.output) }]
      : isNamedTool(item, "websearch") ? linksFromSearchOutput(item.output ?? "") : [];
    for (const candidate of candidates) {
      if (!candidate.url) continue;
      if (isNamedTool(item, "websearch")) {
        if (searchUrls.has(candidate.url)) continue;
        if (searchUrls.size >= 8) break;
        searchUrls.add(candidate.url);
      }
      const existing = byUrl.get(candidate.url);
      if (existing) {
        if (!existing.title && candidate.title) existing.title = candidate.title;
        continue;
      }
      const host = new URL(candidate.url).host;
      const source = { url: candidate.url, host, ...(candidate.title ? { title: candidate.title } : {}) };
      byUrl.set(source.url, source);
      sources.push(source);
    }
  }
  return sources;
}

async function copyText(value: string, label: string): Promise<boolean> {
  try {
    if (!navigator.clipboard?.writeText) throw new Error(t("Pano erişimi kullanılamıyor"));
    await navigator.clipboard.writeText(value);
    return true;
  } catch (error) {
    console.warn(`${label} kopyalanamadı:`, error);
    return false;
  }
}

function CopyActionButton({ value, label, className = "" }: {
  value: string; label: string; className?: string;
}) {
  return <button type="button" aria-label={label} title={label}
    onClick={() => { void copyText(value, label); }}
    className={`flex size-7 items-center justify-center rounded-md text-text-dim transition-colors hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring ${className}`}>
    <Copy size={14} aria-hidden="true" />
  </button>;
}

function jsonText(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2) ?? String(value);
  } catch {
    return String(value);
  }
}

function primaryArgument(input: unknown): string | undefined {
  const fields = ["command", "file_path", "path", "query", "pattern", "url"];
  const record = asRecord(input);
  if (record) {
    for (const field of fields) if (typeof record[field] === "string") return record[field] as string;
  }
  if (Array.isArray(input)) {
    const first = asRecord(input.find((entry) => asRecord(entry)?.path));
    if (first && typeof first.path === "string") {
      return `${first.path}${typeof first.kind === "string" ? ` · ${first.kind}` : ""}`;
    }
  }
  return undefined;
}

function inputFilePath(input: Record<string, unknown>): string | undefined {
  if (typeof input.file_path === "string") return input.file_path;
  return typeof input.path === "string" ? input.path : undefined;
}

function toolStatus(
  item: TranscriptItem,
  active: boolean,
): { label: string; className: string; state: ToolUIPart["state"] } {
  if (item.isError) return { label: t("Hata"), className: "text-error", state: "output-error" };
  if (!item.completed) {
    return active
      ? { label: t("Çalışıyor"), className: "text-warning", state: "input-available" }
      : { label: t("Durduruldu"), className: "text-text-dim", state: "output-available" };
  }
  return { label: t("Tamamlandı"), className: "text-success", state: "output-available" };
}

function editPresentation(item: TranscriptItem): {
  path?: string;
  edits: Array<{ oldText: string; newText: string; replaceAll?: boolean }>;
} | null {
  if (isNamedTool(item, "write")) {
    const input = asRecord(item.input);
    if (input && typeof input.content === "string") {
      const path = inputFilePath(input);
      return { ...(path !== undefined ? { path } : {}), edits: [{ oldText: "", newText: input.content }] };
    }
  }
  if (isNamedTool(item, "edit")) {
    const input = asRecord(item.input);
    if (input && typeof input.old_string === "string" && typeof input.new_string === "string") {
      const path = inputFilePath(input);
      return { ...(path !== undefined ? { path } : {}),
        edits: [{ oldText: input.old_string, newText: input.new_string,
          ...(input.replace_all === true ? { replaceAll: true } : {}) }] };
    }
    if (Array.isArray(item.input)) return { edits: [] };
  }
  if (isNamedTool(item, "multiedit")) {
    const input = asRecord(item.input);
    if (!input || !Array.isArray(input.edits)) return null;
    const edits = input.edits.flatMap((entry) => {
      const edit = asRecord(entry);
      return edit && typeof edit.old_string === "string" && typeof edit.new_string === "string"
        ? [{ oldText: edit.old_string, newText: edit.new_string,
          ...(edit.replace_all === true ? { replaceAll: true } : {}) }] : [];
    });
    const path = inputFilePath(input);
    return { ...(path !== undefined ? { path } : {}), edits };
  }
  return null;
}

function editFileRows(item: TranscriptItem): Array<{ path: string; kind?: string }> | null {
  if (!isNamedTool(item, "edit") || !Array.isArray(item.input)) return null;
  return item.input.flatMap((entry) => {
    const file = asRecord(entry);
    if (!file || typeof file.path !== "string") return [];
    return [{ path: file.path, ...(typeof file.kind === "string" ? { kind: file.kind } : {}) }];
  });
}

function editDiff(presentation: NonNullable<ReturnType<typeof editPresentation>>): string[] {
  return presentation.edits.flatMap((edit) => [
    ...(edit.replaceAll ? [REPLACE_ALL_NOTICE] : []),
    ...createLineDiff(edit.oldText, edit.newText),
  ]);
}

function editChangeCounts(presentation: NonNullable<ReturnType<typeof editPresentation>>) {
  const lines = editDiff(presentation);
  return {
    additions: lines.filter((line) => line.startsWith("+ ")).length,
    deletions: lines.filter((line) => line.startsWith("- ")).length,
  };
}

// What an edit or write changed, as plain lines under the row: no card, title, label or copy button. A failed call
// shows its error text; a patch without per-line content lists the files it touched.
function EditToolPanel({ item, presentation }: {
  item: TranscriptItem;
  presentation: NonNullable<ReturnType<typeof editPresentation>>;
}) {
  if (item.isError) return item.output !== undefined ? <PlainOutput text={item.output} error /> : null;
  const files = editFileRows(item);
  if (files) {
    return <div className="font-mono text-[12px] leading-5 text-foreground">
      {files.map((file, index) => <div key={`${file.path}-${index}`}>{file.path}{file.kind ? ` · ${file.kind}` : ""}</div>)}
    </div>;
  }
  return <PlainDiff presentation={presentation} />;
}

function DiffPieces({ pieces }: { pieces: CodePiece[] }) {
  return <>{pieces.map((piece, index) => piece.change
    ? <span key={index} data-diff-change={piece.change} className="rounded-[3px] [box-decoration-break:clone]"
      style={{ background: `color-mix(in srgb, var(--${piece.change === "add" ? "added" : "red"}) 18%, transparent)` }}>
      {piece.text}</span>
    : <span key={index}>{piece.text}</span>)}</>;
}

// The changed lines as flat +/− rows on a tinted ground (a write is all added lines); the sign column is not
// selectable, so a selection copies only the text. The line and character limits leave their notices last.
function PlainDiff({ presentation }: { presentation: NonNullable<ReturnType<typeof editPresentation>> }) {
  const diff = useMemo(() => truncateRenderedPreviewLines(truncateLineDiff(editDiff(presentation))), [presentation]);
  const rows = useMemo(() => excerptDiffRows(diff.lines), [diff.lines]);
  if (rows.length === 0) return <p className="text-[12px] text-text-dim">{t("Değişiklik yok")}</p>;
  return <BeautifulUI data-tool-diff="" className="max-h-64 overflow-auto font-mono text-[12px] leading-5">
    {rows.map((row, index) => {
      const add = row.type === "add";
      const del = row.type === "del";
      return <div key={index} data-diff-row={row.type}
        className={`flex min-w-0 gap-2 px-1 ${add ? "bg-added/15" : del ? "bg-red-tint" : ""}`}>
        <span aria-hidden="true" className={`w-3 shrink-0 select-none text-center ${add ? "text-added" : del ? "text-red" : "text-ink-3"}`}>
          {add ? "+" : del ? "−" : ""}
        </span>
        <span className={`min-w-0 flex-1 whitespace-pre-wrap break-words ${row.type === "meta" ? "text-ink-3" : "text-ink-2"}`}>
          <DiffPieces pieces={row.pieces} />
        </span>
      </div>;
    })}
    {diff.hidden && <div data-diff-row="meta" className="pl-6 text-ink-3">{RENDERED_PREVIEW_HIDDEN_NOTICE}</div>}
  </BeautifulUI>;
}

interface TodoEntry { content: string; status: "completed" | "in_progress" | "pending"; activeForm?: string }

function todoEntries(item: TranscriptItem): TodoEntry[] | null {
  const todos = asRecord(item.input)?.todos;
  if (!Array.isArray(todos)) return null;
  return todos.flatMap((entry) => {
    const todo = asRecord(entry);
    if (!todo || typeof todo.content !== "string"
      || !["completed", "in_progress", "pending"].includes(String(todo.status))) return [];
    const activeForm = typeof todo.activeForm === "string" ? todo.activeForm
      : typeof todo.active_form === "string" ? todo.active_form : undefined;
    return [{ content: todo.content, status: todo.status as TodoEntry["status"],
      ...(activeForm !== undefined ? { activeForm } : {}) }];
  });
}

function TodoToolPanel({ todos, item, active }: {
  todos: TodoEntry[]; item: TranscriptItem; active: boolean;
}) {
  const completed = todos.filter((todo) => todo.status === "completed").length;
  const title = t("Görevler · {completed}/{todosLength}", { completed, todosLength: todos.length });
  const status = item.completed ? null : toolStatus(item, active);
  const rows = todos.map((todo, index): TaskRow => {
    const text = todo.status === "in_progress" && todo.activeForm?.trim() ? todo.activeForm : todo.content;
    return {
      // The position keeps a row's identity while its text and status change; a new item enters.
      id: `todo-${index}`, label: text, title: text,
      status: todo.status === "completed" ? "done" : todo.status === "in_progress" ? "running" : "pending",
      // The check mark already says done; a pill on every finished item crowds a long list (the word stays for
      // screen readers).
      ...(todo.status === "completed" ? { pill: null } : {}),
      step: index + 1,
      // A todo left in_progress in an earlier turn must not spin forever.
      still: !active,
    };
  });
  return <TaskRows rows={rows} header={title} aria-label={t("Görevler")}
    headerMeta={status ? <span data-todo-status="" className={status.className === "text-warning" ? "text-orange" : undefined}>{status.label}</span> : undefined} />;
}

function planText(item: TranscriptItem): string | null {
  const plan = asRecord(item.input)?.plan;
  return typeof plan === "string" && plan.trim() ? plan : null;
}

// Display-only: the card shows what Claude proposed; approving it is not wired to anything.
function PlanToolPanel({ plan, item, active }: { plan: string; item: TranscriptItem; active: boolean }) {
  const status = item.completed ? null : toolStatus(item, active);
  return <Task defaultOpen data-plan-card className="w-full rounded-lg border border-panel-border bg-surface-raised p-3">
    <TaskTrigger title={t("Plan")} className="w-full text-foreground">
      <button type="button" className="flex w-full items-center gap-2 text-left text-[13px] text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
        <ClipboardList size={15} className="text-text-dim" />
        <span className="font-medium">{t("Plan")}</span>
        {status && <span className={`shrink-0 text-[12px] ${status.className}`}>{status.label}</span>}
        <ChevronDown size={14} className="ml-auto text-text-dim transition-transform group-data-[state=open]:rotate-180" />
      </button>
    </TaskTrigger>
    <TaskContent className="text-[13px] leading-6 text-foreground">
      <MessageResponse>{plan}</MessageResponse>
    </TaskContent>
  </Task>;
}

function parseExitCode(code?: string): number | null {
  const value = code?.trim();
  if (!value || !/^-?\d+$/.test(value)) return null;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

const STEP_ICONS: Record<ActivityKind, ToolStepIcon> = {
  command: "run", read: "read", search: "search", edit: "write", web: "web", mcp: "plug", other: "tool",
};

// A long path keeps its last two segments, so the chip still names the file.
function shortPath(path: string): string {
  const parts = path.split(/[\\/]/).filter(Boolean);
  return parts.length > 3 ? `…/${parts.slice(-2).join("/")}` : path;
}

// The thought's first line, without Markdown marks, as the row's chip.
function thoughtChip(text?: string): string | undefined {
  const line = (text ?? "").split("\n")
    .map((entry) => entry.replace(/^[#>*\-\s]+/, "").replace(/[*_`]/g, "").trim())
    .find(Boolean);
  return line ? line.slice(0, 160) : undefined;
}

function stepStatus(item: TranscriptItem, active: boolean): ToolStepStatus {
  if (item.isError) return "error";
  if (!item.completed) return active ? "running" : "stopped";
  return "done";
}

// The command that ran, then its output; a command still running without output shows only the command.
function BashDetail({ command, output, streaming }: { command: string; output: string; streaming: boolean }) {
  return <Terminal output={trimTerminalOutput(output)} isStreaming={streaming} className="w-full min-w-0 space-y-1">
    {command && <div className="group/command flex min-w-0 items-start gap-1">
      <pre aria-label={t("Komut")} className="max-h-40 min-w-0 flex-1 overflow-auto whitespace-pre-wrap break-words py-1 font-mono text-[12px] leading-5 text-foreground">{command}</pre>
      <CopyActionButton value={command} label={t("Komutu kopyala")}
        className="shrink-0 opacity-0 group-hover/command:opacity-100 focus-visible:opacity-100" />
    </div>}
    {output && <TerminalContent className="max-h-80 py-1 text-[12px] leading-5 text-muted-foreground" />}
  </Terminal>;
}

// Only what the call returned, as plain text under the row (its input is the row's chip and never drawn as raw
// parameters); long output keeps the line and character limits and scrolls past its height.
function PlainOutput({ text, error = false }: { text: string; error?: boolean }) {
  return <pre data-tool-output=""
    className={`max-h-80 overflow-auto whitespace-pre-wrap break-words py-1 font-mono text-[12px] leading-5 ${error ? "text-error" : "text-muted-foreground"}`}>
    {truncateToolOutput(text).text}
  </pre>;
}

// File reads, listings and searches: the path or pattern is already the row's chip, so the row opens only to an
// error, never to the file's content or the matches.
function isFileBrowseTool(item: TranscriptItem): boolean {
  const name = (item.tool ?? "").toLowerCase();
  const suffix = name.split("__").at(-1) ?? "";
  const ownTool = !name.startsWith("mcp__") || name.startsWith("mcp__amadeus__");
  return ["read_file", "grep", "glob", "search_files", "list_files", "ls", "list_dir", "list_directory"].includes(suffix)
    || (ownTool && ["read", "readmediafile"].includes(suffix));
}

// A command's chip without a description: the command itself on one line (the row truncates its width).
function commandChip(command: string): string | undefined {
  const line = command.replace(/\s+/g, " ").trim();
  if (!line) return undefined;
  return line.length > 240 ? `${line.slice(0, 239)}…` : line;
}

// One row of the activity timeline. `animate` lets a running call pulse (only the turn's current activity does);
// `streaming` is a thought still arriving.
function timelineStep(item: TranscriptItem, active: boolean, animate: boolean, streaming: boolean): ToolStep {
  if (item.kind === "thinking") {
    return {
      id: item.id, icon: "think", label: streaming ? t("Düşünüyor…") : t("Düşünme tamamlandı"),
      chip: thoughtChip(item.text), pulse: streaming, open: streaming,
      detail: <div className="text-[12px] leading-5 text-muted-foreground"><MessageResponse>{item.text ?? ""}</MessageResponse></div>,
    };
  }
  const activity = toolActivity(item);
  if (activity.kind === "command") {
    const input = asRecord(item.input);
    const command = typeof input?.command === "string" ? input.command : input?.cmd;
    const text = typeof command === "string" ? command : "";
    const output = item.output ?? "";
    const exitCode = parseExitCode(item.code);
    const failed = Boolean(item.isError || (exitCode !== null && exitCode !== 0));
    const running = !item.completed && active;
    const result = item.completed ? describeCommandResult(text, output, exitCode, Boolean(item.isError)) : null;
    const chip = activity.description ?? commandChip(text);
    return {
      id: item.id, icon: "run", label: activity.label, chip,
      ...(!activity.description && chip ? { chipTitle: text, mono: true } : {}),
      status: failed ? "error" : running ? "running" : !item.completed ? "stopped" : "done",
      ...(failed && exitCode !== null && exitCode !== 0 ? { statusText: t("çıkış kodu {exitCode}", { exitCode }) } : {}),
      meta: result ? <span data-command-result={result.kind}
        className={`shrink-0 font-sans text-[12px] tabular-nums ${commandResultFailed(result) ? "text-error" : "text-text-dim"}`}>
        {commandResultLabel(result)}</span> : undefined,
      pulse: running && animate && !failed,
      open: failed,
      actions: <CopyActionButton value={output} label={t("Terminal çıktısını kopyala")}
        className="pointer-events-none opacity-0 group-hover/tool-row:pointer-events-auto group-hover/tool-row:opacity-100 group-focus-within/tool-row:pointer-events-auto group-focus-within/tool-row:opacity-100" />,
      ...(text || output ? { detail: <BashDetail command={text} output={output} streaming={running} /> } : {}),
    };
  }
  const status = stepStatus(item, active);
  const edit = editPresentation(item);
  if (edit) {
    const counts = editChangeCounts(edit);
    const target = edit.path ?? editFileRows(item)?.map((file) => file.path).join(" · ");
    return {
      id: item.id, icon: "write", label: activity.label,
      chip: activity.description ?? (edit.path ? shortPath(edit.path) : target),
      chipTitle: activity.description ? undefined : target, mono: !activity.description,
      meta: <span className="flex shrink-0 items-center gap-2 font-mono text-[12px] tabular-nums">
        <span className="text-added">+{counts.additions}</span>
        <span className="text-red">−{counts.deletions}</span>
      </span>,
      status, pulse: status === "running" && animate, open: Boolean(item.isError),
      // A failed edit shows its error text; without one there is nothing to open.
      ...(item.isError && !item.output?.trim() ? {} : { detail: <EditToolPanel item={item} presentation={edit} /> }),
    };
  }
  const argument = activity.description ? undefined : primaryArgument(item.input);
  return {
    id: item.id, icon: STEP_ICONS[activity.kind], label: activity.label,
    chip: activity.description ?? (argument && activity.kind === "read" ? shortPath(argument) : argument),
    chipTitle: argument, mono: !activity.description,
    status, pulse: status === "running" && animate, open: Boolean(item.isError),
    // Nothing returned (or only whitespace), or a read that went fine: the row has nothing to open.
    ...(item.output?.trim() && (item.isError || !isFileBrowseTool(item))
      ? { detail: <PlainOutput text={exploreDetail(item) ?? workflowDetail(item) ?? item.output} error={Boolean(item.isError)} /> } : {}),
  };
}

// H6.3b: a readable Explore answer opens as its summary and path:line list (plain text); anything else stays as it is.
function exploreDetail(item: TranscriptItem): string | undefined {
  if (!isExploreTool(item.tool) || !item.completed) return undefined;
  const lines = exploreDetailLines(item.output);
  return lines.length > 0 ? lines.join("\n") : undefined;
}

// H7.4: a readable Workflow answer opens as its result, log and note (plain text); anything else stays as it is.
function workflowDetail(item: TranscriptItem): string | undefined {
  if (!isWorkflowTool(item.tool) || !item.completed) return undefined;
  const lines = workflowDetailLines(item.output);
  return lines.length > 0 ? lines.join("\n") : undefined;
}

// Todo, plan and question calls keep their own cards; every other call and every thought is a timeline row.
function ownPanel(item: TranscriptItem, active: boolean): ReactNode | null {
  if (item.kind !== "tool") return null;
  if (isNamedTool(item, "todowrite") && !item.isError) {
    const todos = todoEntries(item);
    if (todos) return <TodoToolPanel todos={todos} item={item} active={active} />;
  }
  if (isNamedTool(item, "exitplanmode") && !item.isError) {
    const plan = planText(item);
    if (plan) return <PlanToolPanel plan={plan} item={item} active={active} />;
  }
  // A question read back from the saved transcript: the card's read-only summary.
  if (isQuestionToolPanel(item)) return <QuestionToolPanel item={item} />;
  if (isPluginInstallToolPanel(item)) return <PluginInstallToolPanel item={item} />;
  return null;
}

function isTimelineItem(item: TranscriptItem): boolean {
  if (item.kind === "thinking") return true;
  if (item.kind !== "tool") return false;
  if (isNamedTool(item, "todowrite") && !item.isError && todoEntries(item)) return false;
  if (isNamedTool(item, "exitplanmode") && !item.isError && planText(item)) return false;
  return !isQuestionToolPanel(item) && !isPluginInstallToolPanel(item);
}

// Generic tool rows and commands are grouped; todo and edit tools keep their own rows.
function isGroupableTool(item: TranscriptItem): boolean {
  return item.kind === "tool"
    && !isNamedTool(item, "todowrite")
    && !(isNamedTool(item, "exitplanmode") && !item.isError && planText(item))
    && !isQuestionToolPanel(item)
    && !isPluginInstallToolPanel(item)
    && !editPresentation(item);
}

function isPluginInstallToolPanel(item: TranscriptItem): boolean {
  return item.kind === "tool" && isPluginInstallTool(item.tool) && !item.isError && Boolean(item.completed);
}

function isQuestionToolPanel(item: TranscriptItem): boolean {
  return item.kind === "tool" && isNamedTool(item, "askuserquestion") && !item.isError && Boolean(item.completed);
}

// The turn's activity drawn with Beautiful UI Tool Chips. A run of two or more grouped calls gets the folding
// summary; a lone call or thought is a row of its own. Both are this one component, so a lone row that becomes a run
// keeps its state and only the new row plays the entrance.
function ToolTimeline({ items, active, grouped, isLatestActivity, lastThinkingStreaming }: {
  items: TranscriptItem[]; active: boolean; grouped: boolean; isLatestActivity: boolean; lastThinkingStreaming: boolean;
}) {
  const tools = items.filter((item) => item.kind === "tool");
  // A command that exited non-zero is a failure here too, as its own row already shows it.
  const stats = toolGroupStats(tools.map((item) => {
    const exitCode = toolActivity(item).kind === "command" ? parseExitCode(item.code) : null;
    return item.isError || (exitCode !== null && exitCode !== 0)
      ? { ...item, completed: true, isError: true } : item;
  }), active);
  // Untouched groups stay open while a call runs or after a failure and fold into one line when everything
  // finished cleanly; once the user toggles, their choice wins.
  const [override, setOverride] = useState<boolean | null>(null);
  const open = override ?? (stats.running > 0 || stats.error > 0 || lastThinkingStreaming);
  const noun = tools.every((item) => toolActivity(item).kind === "command") ? t("komut") : t("araç");
  const bodyId = useId();
  const showActiveDot = grouped && isLatestActivity && (stats.running > 0 || lastThinkingStreaming);
  const animate = grouped ? isLatestActivity && active : active;
  // A reply token re-renders the turn with the same call items: their rows (and the outputs they read) are kept.
  const sameItems = useSameItems(items);
  const steps = useMemo(() => sameItems.map((item, index) =>
    timelineStep(item, active, animate, lastThinkingStreaming && index === sameItems.length - 1)),
  [sameItems, active, animate, lastThinkingStreaming]);
  const header = !grouped ? undefined
    : noun === t("komut") && stats.done === stats.total ? t("{total} komut çalıştırıldı", { total: stats.total }) : toolGroupLabel(stats, noun);
  return <ToolChips steps={steps} header={header} headerTone={stats.error > 0 ? "error" : undefined}
    bodyId={bodyId} open={open} onOpenChange={setOverride}
    after={showActiveDot ? <div aria-hidden="true" className="flex h-5 items-center pl-1">
      <span className="size-1.5 rounded-full bg-foreground motion-safe:animate-pulse" />
    </div> : undefined} />;
}

// Files the turn edited, for the chip strip under its activity: counts summed per path, a short preview of the
// changed lines for the hover card.
const FILE_PREVIEW_LINES = 12;

function turnFileChanges(items: TranscriptItem[]): { diffs: ToolDiff[]; lines: Record<string, ToolDiffLine[]> } {
  const byPath = new Map<string, { add: number; del: number; lines: ToolDiffLine[] }>();
  for (const item of items) {
    if (item.kind !== "tool" || !item.completed || item.isError) continue;
    const edit = editPresentation(item);
    if (!edit?.path) continue;
    const diff = editDiff(edit);
    const entry = byPath.get(edit.path) ?? { add: 0, del: 0, lines: [] };
    entry.add += diff.filter((line) => line.startsWith("+ ")).length;
    entry.del += diff.filter((line) => line.startsWith("- ")).length;
    entry.lines.push(...diff.map((line): ToolDiffLine => line.startsWith("+ ") ? { text: line.slice(2), tone: "add" }
      : line.startsWith("- ") ? { text: line.slice(2), tone: "del" }
        : { text: line.startsWith("  ") ? line.slice(2) : line, tone: "ctx" }));
    byPath.set(edit.path, entry);
  }
  const names = distinctFileNames([...byPath.keys()]);
  const diffs: ToolDiff[] = [];
  const lines: Record<string, ToolDiffLine[]> = {};
  for (const [path, entry] of byPath) {
    // The full path keys the chip and its preview; the shown name may repeat only in its shortened form.
    diffs.push({ id: path, file: names.get(path)!, add: entry.add, del: entry.del, title: path });
    lines[path] = entry.lines.length > FILE_PREVIEW_LINES
      ? [...entry.lines.slice(0, FILE_PREVIEW_LINES - 1),
        { text: t("… {linesLength} satır daha", { linesLength: entry.lines.length - FILE_PREVIEW_LINES + 1 }), tone: "ctx" }]
      : entry.lines;
  }
  return { diffs, lines };
}

// Each path's shortest trailing segments that no other path shares: "app.ts" alone, "a/app.ts" beside "b/app.ts",
// with "…/" when segments were left out.
function distinctFileNames(paths: string[]): Map<string, string> {
  const segments = new Map(paths.map((path) => [path, path.split(/[\\/]/).filter(Boolean)]));
  const names = new Map<string, string>();
  for (const [path, parts] of segments) {
    let count = 1;
    const tail = (of: string[], size: number) => of.slice(-size).join("/");
    while (count < parts.length
      && paths.some((other) => other !== path && tail(segments.get(other)!, count) === tail(parts, count))) count += 1;
    names.set(path, count < parts.length ? `${count > 1 ? "…/" : ""}${tail(parts, count)}` : path);
  }
  return names;
}

function TurnFileChanges({ items }: { items: TranscriptItem[] }) {
  const { diffs, lines } = turnFileChanges(items);
  if (diffs.length === 0) return null;
  return <ToolDiffChips diffs={diffs} diffLines={lines} />;
}

function approvalTitle(risk?: string, tool?: string): string {
 if (tool === "fs_access") return t("Klasör erişimi");
  // CronCreate's card is a write-risk one, but what it asks is a schedule (H7.2b).
  if (tool === "CronCreate") return t("Zamanlanmış iş kurmak için izin gerekiyor");
  if (tool === "ScheduleWakeup") return t("Uyandırma kurmak için izin gerekiyor");
  if (risk === "exec") return t("Komut çalıştırmak için izin gerekiyor");
  if (risk === "write") return t("Dosya yazmak için izin gerekiyor");
  return t("İzin gerekiyor");
}

function approvalInput(input: unknown): string | null {
  if (input == null) return null;
  if (typeof input === "string") return input || null;

  const json = jsonText(input);
  let output = "";
  let inString = false;
  let escaped = false;
  for (let index = 0; index < json.length; index += 1) {
    const character = json[index]!;
    if (inString && !escaped && character === "\\") {
      const next = json[index + 1];
      if (next === "n" || next === "r") {
        output += next === "n" ? "\n" : "\r";
        index += 1;
      } else {
        output += character;
        escaped = true;
      }
      continue;
    }

    output += character;
    if (inString) {
      if (escaped) escaped = false;
      else if (character === '"') inString = false;
    } else if (character === '"') {
      inString = true;
    }
  }
  return output || null;
}

function approvalTarget(item: TranscriptItem): string {
 if (item.tool === "fs_access") {
 const permission = filesystemPermission(item.signatures?.[0] || "");
 if (permission) return permission.root;
 }
  const argument = primaryArgument(item.input);
  if (argument) return argument;
  if (typeof item.input === "string" && item.input.trim()) return item.input;
  return approvalSummaryWithoutParts(item) || item.tool || "";
}

function approvalDescription(item: TranscriptItem, target: string): string | null {
 if (item.tool === "fs_access") {
 const permission = filesystemPermission(item.signatures?.[0] || "");
 if (permission) return t("{access} erişimi", { access: permission.access });
 }
  const summary = approvalSummaryWithoutParts(item)?.trim();
  return summary && target && summary !== target ? summary : null;
}

// A chain's parts; each row is one item to a screen reader. The texts come from chat-core safe to draw.
function ApprovalParts({ item }: { item: TranscriptItem }) {
  const rows = approvalPartRows(item);
  if (rows.length === 0) return null;
  return <ul data-approval-parts aria-label={t("Komut parçaları")} className="mt-1.5 space-y-1">
    {rows.map((row, index) => <li key={index} className="min-w-0">
      <span className="sr-only select-none">{[row.command, row.label, row.reason].filter(Boolean).join(", ")}</span>
      <div aria-hidden="true">
        <div className="flex min-w-0 items-baseline gap-2">
          <span title={row.command} className="min-w-0 flex-1 truncate font-mono text-[12px] text-muted-foreground">{row.command}</span>
          <span className={`shrink-0 text-[12px] ${row.status === "allowed" ? "text-text-dim" : "text-warning"}`}>{row.label}</span>
        </div>
        {row.reason && <p className="text-[12px] text-text-dim wrap-anywhere">{row.reason}</p>}
      </div>
    </li>)}
  </ul>;
}

function decisionText(decision?: ApprovalDecision): string | null {
  if (decision === "once") return t("izin verildi · bu seferlik");
  if (decision === "session") return t("izin verildi · bu oturum için");
  if (decision === "always") return t("izin verildi · her zaman");
  if (decision === "deny") return t("reddedildi");
  if (decision === "auto") return t("otomatik onaylandı");
  if (decision === "canceled") return t("iptal edildi");
  return null;
}

export function ApprovalCard({ item, pending, decide }: {
  item: TranscriptItem; pending: boolean;
  decide: (id: string, decision: ApprovalChoice) => void;
}) {
  const [detailsOpen, setDetailsOpen] = useState(false);
  const detailsId = useId();
  if (!item.approvalId) return null;
  const input = approvalInput(item.input);
  const decision = decisionText(item.decision);
  const approval = item.decision
    ? { id: item.approvalId, approved: item.decision === "auto" || item.decision === "once" || item.decision === "session" || item.decision === "always" }
    : { id: item.approvalId };
  const state: ToolUIPart["state"] = item.decision ? "approval-responded" : "approval-requested";
  const accepted = item.decision === "auto" || item.decision === "once" || item.decision === "session" || item.decision === "always";
  const mail = mailApproval(item.tool, item.input);
  const target = mail?.text ?? approvalTarget(item);
  const description = mail ? null : approvalDescription(item, target);
  return <Confirmation state={state} approval={approval}
    className={`w-full min-w-0 max-w-none text-foreground [&>*]:min-w-0 ${decision ? "" : "rounded-xl border border-warning/40 bg-surface-raised px-4 py-3.5"}`}>
    {decision ? <div className="flex min-w-0 items-center gap-2 text-[12px]">
      {accepted
        ? <Check aria-hidden="true" size={14} className="shrink-0 text-success" />
        : <X aria-hidden="true" size={14} className="shrink-0 text-error" />}
      {target && <span className={`min-w-0 truncate text-muted-foreground${mail ? "" : " font-mono"}`}>{mail?.title ?? target}</span>}
      {decision && <span className={`ml-auto shrink-0 text-[12px] ${accepted ? "text-text-dim" : item.decision === "deny" ? "text-error" : "text-text-dim"}`}>{decision}</span>}
    </div> : <>
      <div className="flex min-w-0 items-start gap-2">
        <span aria-hidden="true" className="mt-1.5 size-2 shrink-0 rounded-full bg-warning" />
        <div className="min-w-0 flex-1">
          <ConfirmationTitle className="font-semibold text-[14px] leading-5 text-foreground">
            {mail?.title ?? approvalTitle(item.risk, item.tool)}
          </ConfirmationTitle>
          {target && <p className={`mt-1 break-words ${mail ? "text-[13px] leading-5 text-foreground" : "rounded-lg bg-background px-3 py-2 font-mono text-[13px] leading-5 text-foreground"} wrap-anywhere${target.includes("\n") ? " max-h-80 overflow-y-auto whitespace-pre-wrap" : ""}`}>{target}</p>}
          <ApprovalParts item={item} />
        </div>
      </div>
      {input && <div className="ml-3.5 min-w-0">
        <button type="button" aria-expanded={detailsOpen} aria-controls={detailsOpen ? detailsId : undefined}
          onClick={() => setDetailsOpen((open) => !open)}
          className="group/approval-details flex min-h-5 items-center gap-1 rounded-sm text-left text-[12px] text-text-dim transition-colors hover:text-muted-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          <span>{t("Ayrıntılar")}</span>
          <ChevronDown aria-hidden="true" size={12}
            className={`transition-transform ${detailsOpen ? "rotate-180" : ""}`} />
        </button>
        {detailsOpen && <pre id={detailsId}
          className="mt-1 max-h-80 overflow-auto border-l border-panel-border py-0.5 pl-2 font-mono text-[12px] leading-5 text-muted-foreground whitespace-pre-wrap wrap-anywhere">{input}</pre>}
      </div>}
      {description && <p className="ml-3.5 text-[12px] text-text-dim">{description}</p>}
      <div className="space-y-1">
        {/* A chain keeps only the parts that wait for approval, so listing every signature would be wrong. */}
        {item.onceOnly === false && !mail && (item.parts
          ? <p className="text-[12px] text-text-dim">{t("Her zaman izin ver yalnız onay bekleyen parçaları kaydeder.")}</p>
          : item.signatures && item.signatures.length > 0 && <p className="break-words text-[12px] text-text-dim wrap-anywhere">
            {t("Her zaman izin ver şunu kapsar:")}{" "}<span className="font-mono wrap-anywhere">{item.signatures.map(permissionLabel).join(", ")}</span>
          </p>)}
        <ConfirmationActions className="mt-1">
          <ConfirmationAction className="border-border bg-transparent text-foreground hover:bg-muted" variant="outline" disabled={pending} onClick={() => decide(item.approvalId!, "deny")}>{t("Reddet")}</ConfirmationAction>
          {item.onceOnly === false && !mail && <ConfirmationAction className="border-border bg-transparent text-foreground hover:bg-muted" variant="outline" disabled={pending} onClick={() => decide(item.approvalId!, "always")}>{t("Her zaman izin ver")}</ConfirmationAction>}
          <ConfirmationAction className="border-foreground bg-foreground text-background hover:bg-foreground/90" disabled={pending} onClick={() => decide(item.approvalId!, "once")}>{mail ? t("Onayla") : t("Sadece bu seferlik")}</ConfirmationAction>
        </ConfirmationActions>
        {item.onceOnly === true && <p className="text-[12px] text-text-dim wrap-anywhere">
          {item.alwaysUnavailableReason
            ? t("Bu komut yalnız tek seferlik onaylanabilir. Neden: {alwaysUnavailableReason}", { alwaysUnavailableReason: visibleText(item.alwaysUnavailableReason) })
            : t("Bu komut yalnız tek seferlik onaylanabilir.")}
        </p>}
      </div>
      {item.approvalError && <p role="alert" className="text-xs text-warning">{shownNoticeText(item.approvalError)}</p>}
    </>}
  </Confirmation>;
}

function MessagePart({ item, isStreaming, active, approvalPending, decideApproval }: {
  item: TranscriptItem; isStreaming: boolean; active: boolean; approvalPending: string[];
  decideApproval: (id: string, decision: ApprovalChoice) => void;
}) {
  if (item.kind === "done") return null;
  if (isMidTurnUser(item)) return <MidTurnUserMessage item={item} />;
  // An automation's accepted result (H7.2d) names its source above the text, as its notices do.
  if (item.kind === "text") return <div data-selection-actions="" className="text-[13px] leading-6 text-foreground">
    {item.source && <p data-automation-result-source="" className="mb-1 flex items-center gap-1.5 text-[12px] leading-5 text-text-dim">
      <Bell aria-hidden="true" size={13} strokeWidth={1.75} className="shrink-0" />{automationSourceLine(item)}
    </p>}
    <ResponseMarkdown text={item.text ?? ""} streaming={isStreaming} />
  </div>;
  if (item.kind === "image") return <GeneratedImage item={item} />;
  if (item.kind === "thinking" || item.kind === "tool") {
    return ownPanel(item, active) ?? <ToolTimeline items={[item]} active={active} grouped={false}
      isLatestActivity={active} lastThinkingStreaming={isStreaming} />;
  }
  if (isQuestionApproval(item)) return <QuestionCard item={item} />;
  if (isPluginInstallApproval(item)) return <PluginInstallRequestCard item={item} />;
  const planApproval = planApprovalOf(item);
  if (planApproval) return <PlanApprovalCard approval={planApproval} decision={item.decision} mode={item.mode} />;
  if (item.kind === "approval") return <ApprovalCard item={item}
    pending={approvalPending.includes(item.approvalId ?? "")} decide={decideApproval} />;
  if (item.kind === "waiting_account") return <WaitingAccountLine item={item} />;
  if (item.kind === "fast_warning" && (item.fromAccount || item.toAccount)) return <AccountSwitchLine item={item} />;
  if (item.kind === "fast_warning") return <p className="text-[12px] text-text-dim">{shownNoticeText(item.text ?? "")}</p>;
  if (item.kind === "stopped") return <p className="text-[12px] text-text-dim">{shownNoticeText(item.text ?? "")}</p>;
  if (item.kind === "compact") return <CompactMarker item={item} />;
  // A usage-limit failure is not a fault in the answer: the card above the composer carries the detail, so the
  // transcript keeps a short neutral line.
  const limit = item.kind === "error" ? usageLimitOf(item) : null;
  if (limit) return <UsageLimitLine kind={limitKindLabel(limit)} account={limit.account} />;
  if (item.kind === "error") return <p role="alert" className="text-[13px] text-error">{shownNoticeText(item.text ?? "")}</p>;
  return null;
}

// Accounts are named by their display label (use-account-labels), never by id; an id the account list does not hold
// leaves only the brand.
function UsageLimitLine({ kind, account }: { kind?: string; account?: string }) {
  const [label] = useAccountLabels(account);
  return <p data-usage-limit-line="" className="text-[12px] text-text-dim">
    {usageLimitTitle()}{kind ? ` · ${kind}` : ""}{label ? ` · ${label}` : ""}
  </p>;
}

// With the account named, only that account is known to be waiting (the chat may be bound to it); "Tüm" is said only
// when the gateway did not name one.
function WaitingAccountLine({ item }: { item: TranscriptItem }) {
  const [label] = useAccountLabels(item.account);
  const brand = item.brand ? providerName(item.brand) : "";
  const who = label ? t("{name} limitte", { name: label }) : item.account ? t("{name} limitte", { name: brand ? t("{brand} hesabı", { brand }) : t("Hesap") })
    : t("Tüm {brand} hesapları limitte", { brand: brand || t("marka") });
  return <p data-waiting-account="" className="text-[12px] text-text-dim">
    {who}{retryTime(item.retryAt) ? t(" · {retryTime} civarı yeniden denenecek", { retryTime: retryTime(item.retryAt) }) : ""}
  </p>;
}

// "Hesap değişti: A → B (neden)", written here from the notice's fields with the accounts' labels (the gateway's own
// line names them by id). An account the list does not hold is named by its brand only, or not at all.
function AccountSwitchLine({ item }: { item: TranscriptItem }) {
  const [from, to] = useAccountLabels(item.fromAccount, item.toAccount);
  const brand = item.brand ? providerName(item.brand) : undefined;
  const reason = accountSwitchReason(item.errorClass);
  const fromName = from ?? brand, toName = to ?? brand;
  const accounts = fromName && toName ? `: ${fromName} → ${toName}` : "";
  return <p data-account-switch="" className="text-[12px] text-text-dim">
    {`${t("Hesap değişti")}${accounts}${reason ? ` (${reason})` : ""}`}
  </p>;
}

function CompactMarker({ item }: { item: TranscriptItem }) {
  const label = compactLabel(item);
  return <div role="separator" aria-label={label} data-compact-marker="" className="flex items-center gap-3">
    <span aria-hidden="true" className="h-px flex-1 bg-panel-border" />
    <span className="shrink-0 text-[12px] text-text-dim">{label}</span>
    <span aria-hidden="true" className="h-px flex-1 bg-panel-border" />
  </div>;
}

function AssistantMark({ assistant, animated }: { assistant: AssistantIdentity; animated: boolean }) {
  if (assistant.agent) return <AgentAvatar agent={assistant.agent} animated={animated} size={22} />;
  if (assistant.brand === "claude") return <ClaudeLogoIcon size={22} />;
  if (assistant.brand === "codex") return <CodexBrandLogoIcon size={22} />;
  if (assistant.brand === "antigravity") return <AntigravityLogoIcon size={22} />;
  if (assistant.brand === "ollama") return <OllamaLogoIcon size={22} />;
  return null;
}

function retryTime(retryAt?: string): string | null {
  if (!retryAt) return null;
  const date = new Date(retryAt);
  if (Number.isNaN(date.getTime()) || date.getUTCFullYear() <= 1) return null;
  return new Intl.DateTimeFormat(locale(), {
    hour: "2-digit", minute: "2-digit", hourCycle: "h23",
  }).format(date);
}

// A source opens and is copied like any link of the answer; its address passed validHttpUrl in extractSources.
function openSource(source: StreamingSource, anchor?: Element): void {
  void openAndCopyLink(source.href, anchor);
}

function streamingSources(sources: TranscriptSource[]): StreamingSource[] {
  return sources.map((source) => ({ name: source.title ?? source.url, domain: source.host, href: source.url }));
}

const CHUNK_TONES: Record<string, string> = { PDF: "bg-red", CSV: "bg-added", XLSX: "bg-added", MD: "bg-orange", URL: "bg-accent" };

// A chunk whose file type is unknown shows its kind instead of a letter.
const CHUNK_KIND_ICONS: Record<TranscriptContextChunk["kind"], ReactNode> = {
  project: <FileText aria-hidden="true" size={9} strokeWidth={2.5} />,
  vault: <NotebookText aria-hidden="true" size={9} strokeWidth={2.5} />,
  recall: <MessageSquare aria-hidden="true" size={9} strokeWidth={2.5} />,
};

function contextCardChunks(chunks: TranscriptContextChunk[], onOpenProjectSource?: (sourceId: number) => void): ContextChunk[] {
  return chunks.map((chunk) => ({
    id: chunk.id, title: chunk.title, chars: chunk.chars, body: chunk.preview, source: chunk.source,
    ...(chunk.badge ? { badge: chunk.badge } : { icon: CHUNK_KIND_ICONS[chunk.kind] }),
    tone: (chunk.badge && CHUNK_TONES[chunk.badge]) || "bg-line-strong",
    ...(chunk.projectSourceId !== undefined && onOpenProjectSource
      ? { onOpen: () => onOpenProjectSource(chunk.projectSourceId!) } : {}),
  }));
}

function turnSummary(items: TranscriptItem[], done?: TranscriptItem): string[] {
  const error = [...items].reverse().find((item) => item.kind === "error");
  const status = error ? /zaman aşım|timed? ?out|timeout/i.test(error.text ?? "")
    ? t("Tur zaman aşımına uğradı") : t("Tur başarısız") : t("Tur tamamlandı");
  const tools = items.filter((item) => item.kind === "tool").length;
  const summary = tools ? [status, t("{tools} araç", { tools })] : [status];
  const tokens = formatTokenCount(done?.inputTokens, done?.outputTokens);
  if (tokens) summary.push(t("{tokens} token", { tokens }));
  if (done?.costUsd !== undefined && done.costUsd !== null) summary.push(`$${done.costUsd.toLocaleString(locale(), { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`);
  return summary;
}

// The previous array while every element is the same object, so a memo keyed by it holds across re-renders that
// rebuild the list without changing its items.
function useSameItems(items: TranscriptItem[]): TranscriptItem[] {
  const previous = useRef(items);
  const same = previous.current.length === items.length
    && previous.current.every((item, index) => item === items[index]);
  useLayoutEffect(() => { if (!same) previous.current = items; });
  return same ? previous.current : items;
}

export function AssistantTurn({ turn, assistant, sending, latest, canRetry, approvalPending,
  decideApproval, onRetry, compacting = false, compactStartIds, startedAt, followUps, onFollowUp, onOpenProjectSource }: {
  turn: TranscriptTurn; assistant: AssistantIdentity; sending: boolean; latest: boolean;
  canRetry: boolean; approvalPending: string[];
  decideApproval: (id: string, decision: ApprovalChoice) => void;
  onRetry?: (prompt: string, attachments: AttachmentMetadata[]) => void;
  // The chat's context is being compacted (a compaction asked by the person, or one inside this turn): the
  // working indicator of the running turn says so.
  compacting?: boolean;
  // While compacting: the transcript's item ids when the compaction began (see turnWorkingLabel).
  compactStartIds?: ReadonlySet<string>;
  // When the turn began (epoch ms); the working indicator's timer counts from it, across remounts.
  startedAt?: number;
  // Suggested next questions under a finished latest turn. Nothing produces them yet (the gateway sends none); with
  // them and `onFollowUp` the turn lists them, and a chosen one is sent like a typed message.
  followUps?: string[];
  onFollowUp?: (text: string) => void;
  // Opens a project source (a context chunk's chip) in the chat's project; without it the chip is not a button.
  onOpenProjectSource?: (sourceId: number) => void;
}) {
  const done = [...turn.items].reverse().find((item) => item.kind === "done");
  const failed = turn.items.some((item) => item.kind === "error");
  const text = turn.items.filter((item) => item.kind === "text").map((item) => item.text ?? "").filter(Boolean).join("\n\n");
  const todos = turn.items.filter((item) => item.kind === "tool" && isNamedTool(item, "todowrite"));
  const lastSuccessfulTodo = todos.filter((item) => item.completed && !item.isError).at(-1);
  const firstPendingTodo = !lastSuccessfulTodo && todos[0] && !todos[0].completed && !todos[0].isError
    ? todos[0] : undefined;
  const todoCardId = (lastSuccessfulTodo ?? firstPendingTodo)?.id;
  // Sources and context chunks come only from tool items. Streaming replaces one item at a time and keeps the others'
  // references, so the turn's tool items stay the same array until a tool item changes, and the outputs are not
  // parsed again on every streamed token (nor in earlier turns, whose items array is rebuilt with each update).
  const toolItems = useSameItems(turn.items.filter((item) => item.kind === "tool"));
  const extracted = useMemo(() => extractSources(toolItems), [toolItems]);
  const sourcesKey = extracted.map((source) => `${source.url}\n${source.title ?? ""}`).join("\n");
  // Keyed by content: the items array is new on every update, and the chips' context should not change with it.
  const sources = useMemo(() => streamingSources(extracted), [sourcesKey]);
  const chunks = useMemo(() => extractContextChunks(toolItems), [toolItems]);
  const chunksKey = chunks.map((chunk) => `${chunk.id}\n${chunk.chars}`).join("\n");
  // Keyed by content like the sources, so an open fold is not rebuilt on every streamed token.
  const context = useMemo<StreamingContext | undefined>(() => chunks.length === 0 ? undefined : {
    label: t("{chunksLength} parça kullanıldı", { chunksLength: chunks.length }),
    children: <ContextCards chunks={contextCardChunks(chunks, onOpenProjectSource)} />,
  }, [chunksKey, onOpenProjectSource]);
  // A plan awaiting approval is shown by its approval card; the stream's own ExitPlanMode call is the same plan.
  const planCallIds = new Set(turn.items.map((item) => planApprovalOf(item)?.callId).filter((id): id is string => Boolean(id)));
  // Likewise a question: while its card is in the turn, the card stands for the AskUserQuestion call.
  const questionCallIds = new Set(turn.items.filter((item) => isQuestionApproval(item) || isPluginInstallApproval(item))
    .map((item) => item.callId).filter((id): id is string => Boolean(id)));
  // The bot the chat talks to, when it is a registered one: the install window may add skills to it.
  const requestAgent = assistant.agent && !rawBrandForAgent(assistant.agent) && !isSearchWorkerAgent(assistant.agent)
    ? { id: assistant.agent.id, name: assistant.agent.name } : null;
  const retry = retryMessagePayload(turn.user);
  const retryPrompt = retry.prompt;
  const canRetryTurn = Boolean(done && latest && !sending && canRetry && onRetry && retryPrompt);
  const live = sending && latest;
  // Under the running turn's content for as long as it runs (see turnWorkingLabel for when it steps aside).
  const working = turnWorkingLabel({ items: turn.items, running: live, compacting, compactStartIds });
  const ready = Boolean(done || (failed && !live));
  const actions: StreamingAction[] = [];
  if (text) actions.push({ key: "copy", icon: "copy", label: t("Kopyala"), doneLabel: t("Kopyalandı"),
    onClick: async () => { if (!await copyText(text, t("Yanıt"))) throw new Error("copy failed"); } });
  if (canRetryTurn) actions.push({ key: "retry", icon: "retry", label: t("Yeniden dene"),
    onClick: () => onRetry?.(retryPrompt, retry.attachments) });
  const shownFollowUps = latest && !sending && onFollowUp ? followUps ?? [] : [];
  const mark = <AssistantMark animated={live} assistant={assistant} />;
  return <PluginRequestAgentContext.Provider value={requestAgent}><div className="flex min-w-0 items-start gap-[14px]">
    {mark && <div className="mt-0.5 flex size-[22px] shrink-0 items-center justify-center">{mark}</div>}
    <div className="min-w-0 flex-1 space-y-3">
      {assistant.label && <div className="flex min-h-[22px] items-center text-[13px] font-medium text-foreground">{assistant.label}</div>}
      <ResponseSourcesProvider sources={sources} onOpen={openSource} animate={live}>
      <StreamingText ready={ready} actions={actions} meta={ready ? turnSummary(turn.items, done).join(" · ") : undefined}
        sources={sources} onOpenSource={openSource} followUps={shownFollowUps} context={context}
        onFollowUp={onFollowUp ? (question) => onFollowUp(question) : undefined}>
      <div className="space-y-3">
      {segmentToolRuns(
        turn.items.map((item, index) => ({ item, index })).filter(({ item }) => !(item.kind === "tool"
          && isNamedTool(item, "todowrite") && !item.isError && item.id !== todoCardId)
          && !(item.kind === "tool" && isNamedTool(item, "exitplanmode") && item.callId && planCallIds.has(item.callId))
          && !(item.kind === "tool" && (isNamedTool(item, "askuserquestion") || isPluginInstallTool(item.tool)) && item.callId && questionCallIds.has(item.callId))),
        (item) => item.kind === "thinking" || isGroupableTool(item),
      ).flatMap((segment) => segment.kind === "group" && segment.entries.filter(({ item }) => item.kind === "tool").length < 2
        ? segment.entries.map((entry) => ({ kind: "single" as const, entry })) : [segment]
      ).map((segment) => segment.kind === "group"
        ? <ToolTimeline key={segment.entries[0]!.item.id} items={segment.entries.map(({ item }) => item)}
          active={sending && latest} grouped
          isLatestActivity={sending && latest && segment.entries.at(-1)?.index === turn.items.length - 1}
          lastThinkingStreaming={sending && latest && segment.entries.at(-1)?.index === turn.items.length - 1
            && segment.entries.at(-1)?.item.kind === "thinking"} />
        // Same component and key as the group it may grow into, so the row keeps its state.
        : isTimelineItem(segment.entry.item)
          ? <ToolTimeline key={segment.entry.item.id} items={[segment.entry.item]} active={sending && latest}
            grouped={false} isLatestActivity={sending && latest}
            lastThinkingStreaming={sending && latest && segment.entry.index === turn.items.length - 1
              && segment.entry.item.kind === "thinking"} />
        : <MessagePart key={segment.entry.item.id} item={segment.entry.item}
          isStreaming={sending && latest && segment.entry.index === turn.items.length - 1
            && (segment.entry.item.kind === "thinking" || segment.entry.item.kind === "text")}
          active={sending && latest}
          approvalPending={approvalPending} decideApproval={decideApproval} />)}
      <TurnFileChanges items={turn.items} />
      {/* Last in the body and only ever this one element: new items land above it, and a label change re-renders it
          without remounting, so the timer keeps counting. */}
      {working && <BeautifulUI data-turn-working="" className="flex min-h-[22px] items-center">
        <LoadingState label={working} startedAt={startedAt} />
      </BeautifulUI>}
      </div>
      </StreamingText>
      </ResponseSourcesProvider>
    </div>
  </div></PluginRequestAgentContext.Provider>;
}

export function UserMessage({ item, onEdit, onBranch, agents = [], skills = [], onEditingChange }: {
  item: TranscriptItem; onEdit?: (prompt: string, attachments: NonNullable<TranscriptItem["attachments"]>, skillIds: string[]) => void;
  onBranch?: () => void;
  agents?: Agent[];
  skills?: DashboardSkill[];
  onEditingChange?: (editing: boolean) => void;
}) {
  if (item.kind === "room_update") return <RoomUpdateMessage item={item} agents={agents} />;
  return <EditableUserMessage item={item} onEdit={onEdit} onBranch={onBranch} skills={skills} onEditingChange={onEditingChange} />;
}

interface RoomUpdateEntry {
  agent_id: string;
  content: string;
  truncated?: boolean;
}

function RoomUpdateMessage({ item, agents }: { item: TranscriptItem; agents: Agent[] }) {
  const record = asRecord(item.input);
  const entries = Array.isArray(record?.messages) ? record.messages.flatMap((value): RoomUpdateEntry[] => {
    const message = asRecord(value);
    return typeof message?.agent_id === "string" && typeof message.content === "string"
      ? [{ agent_id: message.agent_id, content: message.content, truncated: message.truncated === true }]
      : [];
  }) : [];

  return <section className="ml-9 min-w-0 self-stretch rounded-lg border border-panel-border bg-surface-raised px-3 py-2.5">
    <h3 className="mb-2 text-[12px] font-medium text-muted-foreground">{t("Yardımcı bot güncellemesi")}</h3>
    <div className="space-y-3">
      {entries.map((entry, index) => {
        const agent = entry.agent_id === "user"
          ? { id: "user", name: t("Sen"), brand: "", engine: null, disabled: false }
          : agentFor(agents, entry.agent_id);
        return <RoomUpdateEntryView key={`${entry.agent_id}:${index}`} entry={entry} agent={agent} />;
      })}
      {entries.length === 0 && <p className="text-[12px] text-text-dim">{t("Yardımcı bot mesajı bulunamadı.")}</p>}
    </div>
  </section>;
}

function RoomUpdateEntryView({ entry, agent }: { entry: RoomUpdateEntry; agent: Agent }) {
  const [expanded, setExpanded] = useState(false);
  const long = entry.content.length > 360 || entry.content.split(/\r?\n/).length > 6;
  return <article className="min-w-0">
    <div className="mb-1 flex min-h-4 items-center gap-2">
      <AgentAvatar agent={agent} size={16} />
      <span className="text-[12px] font-medium text-foreground">{agent.name}</span>
    </div>
    <div className={`pl-6 text-[12px] leading-[21px] text-foreground ${expanded ? "" : "max-h-[126px] overflow-hidden"}`}>
      <MessageResponse>{entry.content}</MessageResponse>
    </div>
    {entry.truncated && <p className="pl-6 text-[11px] text-text-dim">{t("Mesaj 4.000 karakterde kısaltıldı.")}</p>}
    {long && <button type="button" onClick={() => setExpanded((value) => !value)}
      className="ml-6 mt-1 text-[12px] text-muted-foreground underline-offset-2 hover:underline">
      {expanded ? t("Daha az") : t("Devamı")}
    </button>}
  </article>;
}

function SkillTokenPills({ skills, onRemove }: {
  skills: DashboardSkill[];
  onRemove?: (skillId: string) => void;
}) {
  if (!skills.length) return null;
  return <span className="mr-2 inline-flex flex-wrap align-middle gap-1.5">
    {skills.map((skill) => <span key={skill.id} className="inline-flex h-6 items-center gap-1 rounded-full border border-panel-border bg-surface-raised px-2 font-mono text-[11px] leading-none text-text-dim">
      /{skill.name}
      {onRemove && <button type="button" aria-label={t("{skillName} becerisini kaldır", { skillName: skill.name })} onClick={() => onRemove(skill.id)}
        className="ml-0.5 flex size-3.5 items-center justify-center rounded-full text-text-dim hover:bg-surface hover:text-foreground">×</button>}
    </span>)}
  </span>;
}

// A message the model read while the turn ran: the user bubble's look, inside the turn, with no actions.
function MidTurnUserMessage({ item }: { item: TranscriptItem }) {
  return <div className="flex justify-end">
    <div data-mid-turn-user="" data-selection-actions="" className="min-w-0 max-w-[72%] rounded-xl bg-surface px-4 py-3 text-[13px] leading-5 text-foreground">
      <span className="whitespace-pre-wrap wrap-anywhere">{item.text ?? ""}</span>
    </div>
  </div>;
}

function EditableUserMessage({ item, onEdit, onBranch, skills, onEditingChange }: {
  item: TranscriptItem; onEdit?: (prompt: string, attachments: NonNullable<TranscriptItem["attachments"]>, skillIds: string[]) => void;
  onBranch?: () => void;
  skills: DashboardSkill[];
  onEditingChange?: (editing: boolean) => void;
}) {
  // The gateway's own opening line of a wake-up turn is the app's text, not the person's.
  const text = /^(wakeup|subagent-wake):/.test(item.id) ? tServer(item.text ?? "") : item.text ?? "";
  const parsedMessage = parseLeadingSkills(text, skills);
  const [editing, setEditing] = useState(false);
  const [draft, setDraft] = useState(text);
  const [draftSkills, setDraftSkills] = useState<DashboardSkill[]>([]);
  const [editWidth, setEditWidth] = useState<number | null>(null);
  const bubbleRef = useRef<HTMLDivElement>(null);
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  useLayoutEffect(() => {
    if (editing) textareaRef.current?.focus({ preventScroll: true });
  }, [editing]);
  useLayoutEffect(() => {
    const textarea = textareaRef.current;
    if (!editing || !textarea) return;
    textarea.style.height = "0px";
    textarea.style.height = `${Math.max(textarea.scrollHeight, 44)}px`;
  }, [draft, editing]);

  const cancelEdit = () => {
    setEditing(false);
    onEditingChange?.(false);
    setDraft(text);
    setDraftSkills([]);
  };
  const submitEdit = () => {
    const trimmed = draft.trim();
    if (!trimmed || !onEdit) return;
    const parsedDraft = parseLeadingSkills(trimmed, skills);
    const selectedSkills = parsedDraft.skills.length ? parsedDraft.skills : draftSkills;
    const prompt = parsedDraft.skills.length ? parsedDraft.rest : trimmed;
    onEdit(prompt, item.attachments ?? [], selectedSkills.map((skill) => skill.id));
    setEditing(false);
    onEditingChange?.(false);
  };

  return <div className="group/user flex min-w-0 max-w-[72%] flex-col items-end self-end"
    style={editing && editWidth !== null ? { width: editWidth } : undefined}>
    {editing ? <>
      {item.attachments && item.attachments.length > 0 && <MessageAttachments attachments={item.attachments} />}
      <SkillTokenPills skills={draftSkills} onRemove={(skillId) =>
        setDraftSkills((current) => current.filter((skill) => skill.id !== skillId))} />
      <textarea ref={textareaRef} aria-label={t("Mesajı düzenle")} value={draft}
        onChange={(event) => setDraft(event.target.value)}
        onKeyDown={(event) => {
          if (event.key === "Escape") { event.preventDefault(); cancelEdit(); }
          else if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
            event.preventDefault(); submitEdit();
          }
        }}
        className="min-h-11 w-full resize-none overflow-hidden rounded-xl border border-panel-border bg-surface px-4 py-3 text-[13px] leading-5 text-foreground outline-none focus-visible:ring-1 focus-visible:ring-ring" />
      <div className="flex h-8 items-center gap-2">
        <button type="button" onClick={cancelEdit}
          className="rounded-md px-2 py-1 text-xs text-text-dim transition-colors hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          {t("İptal")}
        </button>
        <button type="button" disabled={!draft.trim()} onClick={submitEdit}
          className="rounded-md bg-foreground px-2.5 py-1 text-xs text-composer-ink disabled:opacity-40 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          {t("Yeni sohbette gönder")}
        </button>
      </div>
    </> : <>
      {isWakeupTurn(item) && <span data-wakeup-user="" className="mb-1 text-[12px] text-text-dim">{t("Zamanlanmış uyandırma")}</span>}
      {autoResumeKindOf(item) && <span data-auto-resume-user="" className="mb-1 text-[12px] text-text-dim">
        {autoResumeKindOf(item) === "continue" ? t("Otomatik devam · limit sıfırlandıktan sonra gönderildi")
          : t("Otomatik devam · aynı mesaj limit sıfırlandıktan sonra yeniden gönderildi")}
      </span>}
      {item.attachments && item.attachments.length > 0 && <MessageAttachments attachments={item.attachments} />}
      <div ref={bubbleRef} data-selection-actions="" className="min-w-0 rounded-xl bg-surface px-4 py-3 text-[13px] leading-5 text-foreground">
        <SkillTokenPills skills={parsedMessage.skills} />
        {parsedMessage.rest && <span className="whitespace-pre-wrap wrap-anywhere">{parsedMessage.rest}</span>}
      </div>
      <div className="flex h-7 items-center gap-0.5 opacity-0 transition-opacity group-hover/user:opacity-100 group-focus-within/user:opacity-100">
        {onEdit && <button type="button" aria-label={t("Düzenle ve yeniden gönder")} title={t("Düzenle ve yeni sohbette yeniden gönder: bu mesajdan önceki konuşmayla yeni sohbet açılır")}
          onClick={() => {
            setDraft(parsedMessage.rest);
            setDraftSkills(parsedMessage.skills);
            setEditWidth(bubbleRef.current?.getBoundingClientRect().width ?? null);
            setEditing(true);
            onEditingChange?.(true);
          }}
          className="flex size-7 items-center justify-center rounded-md text-text-dim transition-colors hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          <Pencil size={14} aria-hidden="true" />
        </button>}
        {onBranch && <button type="button" aria-label={t("Buradan dallan")} title={t("Buradan dallan: bu yanıta kadar olan konuşmayla yeni sohbet açılır, mesaj değişmez")}
          onClick={onBranch}
          className="flex size-7 items-center justify-center rounded-md text-text-dim transition-colors hover:bg-surface hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
          <GitBranch size={14} aria-hidden="true" />
        </button>}
        <CopyActionButton value={text} label={t("Kopyala")} />
      </div>
    </>}
  </div>;
}
