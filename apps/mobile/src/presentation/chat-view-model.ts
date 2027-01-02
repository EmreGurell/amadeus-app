import { exploreDetailLines, isExploreResult, isExploreTool, isWorkflowResult, isWorkflowTool, workflowDetailLines } from '@amadeus/chat-core';
import { approvalCardModel, type ApprovalCardModel } from './approval-card-model.ts';
import { describeCommandResult, type CommandResult } from './command-result.ts';
import { isExitPlanMode, planApprovalModel, planCallIds, type PlanApprovalModel } from './plan-approval-model.ts';
import { questionCallIds, questionCardModel, type QuestionCardModel } from './question-card-model.ts';
import { pluginInstallCallIds, pluginInstallCardModel, type PluginInstallCardModel } from './plugin-install-card-model.ts';
import { contextUsageOf, type ContextUsage } from './context-usage.ts';
import { toolActivity, type ActivityKind } from './tool-activity.ts';
import { hiddenTodoIds, isTodoWrite, isTurnStart, todoEntries, type TodoStatus } from './todo-model.ts';
import {
  automationSourceLine, autoResumeKindOf, fileNameLine, isDirectlyOpenable, oneLine, segmentToolRuns, toolGroupLabel, toolGroupStats,
  type AttachmentMetadata, type IndexedItem, type TranscriptItem,
} from '@amadeus/chat-core';

export type ToolStatus = 'running' | 'stopped' | 'done' | 'error';
// `note` is the one-line reason of a refused call (e.g. a protected file), shown without opening the row.
// `kind`/`label`/`description` are the desktop's natural-language row text (tool-activity.ts); `name` and
// `params` (the input as JSON) only show in the opened details; `statusText` is the desktop's status word.
export interface ToolEntry {
  key: string; name: string; status: ToolStatus; detail: string; note?: string;
  kind: ActivityKind; label: string; description?: string; params?: string; statusText?: string;
  command?: string;
  commandResult?: CommandResult;
}

const APPROVAL_DENIED_CODE = 'amadeus_approval_denied';
const NOTE_LIMIT = 140;

// A group holds tool calls and the thinking between them in order (`parts`); `entries` is the tool-only view.
// `open` is the starting state: running, failed or still-thinking groups start open, the rest folded.
// `latest` marks the group that holds the turn's newest item while the turn streams (desktop `isLatestActivity`):
// only that group animates and draws the trailing dot, and only while `activeDot` (a call runs or thinking streams).
// A thinking part is `streaming` when it is the turn's newest item of a streaming turn: the label reads live then.
export type GroupPart =
  | { key: string; kind: 'tool'; entry: ToolEntry }
  | { key: string; kind: 'thinking'; text: string; streaming: boolean };

export type ChatRow =
  | { key: string; kind: 'context'; usage: ContextUsage }
  // `autoResume`: a user message sent to resume after a usage limit (by the server or from the card): "Otomatik devam".
  // `source` on a text row: the automation whose result was written to this chat (H7.2e), "Otomasyon: <ad>".
  | { key: string; kind: 'user' | 'text' | 'error' | 'stopped'; text: string; attachments?: AttachmentMetadata[]; autoResume?: true; source?: string }
  // The model's notice to the person (NotifyUser, H7.3a): plain text; `time` is the local HH:mm it was sent at.
  // `source` (here and on files and pages) is the sender's name when it was a sub-agent (H7.3e-1).
  | { key: string; kind: 'notice'; text: string; title?: string; time?: string; source?: string }
  // Files the model handed to the person (SendFileToUser, H7.3c): the caption is plain text.
  | { key: string; kind: 'files'; caption?: string; time?: string; source?: string; files: FileEntry[] }
  // A page the model shows (Artifact, H7.3d): `detail` is its version and size, `hint` what can be done with it.
  | { key: string; kind: 'page'; title: string; time?: string; source?: string; detail: string; hint: string }
  | { key: string; kind: 'thinking'; text: string; streaming: boolean }
  | { key: string; kind: 'tool'; entry: ToolEntry }
  | { key: string; kind: 'tools'; label: string; entries: ToolEntry[]; parts: GroupPart[]; open: boolean; hasError: boolean;
    latest: boolean; activeDot: boolean }
  | { key: string; kind: 'approval'; card: ApprovalCardModel }
  | { key: string; kind: 'plan'; card: PlanApprovalModel }
  | { key: string; kind: 'question'; card: QuestionCardModel }
  | { key: string; kind: 'plugin_install'; card: PluginInstallCardModel }
  | { key: string; kind: 'todo'; card: TodoCard };

// Desktop TodoToolPanel: "Görevler · done/total", one line per item (the active form while in progress), and the
// call's status word only while it has not completed. `spinning`: an in-progress item animates only in a streaming
// turn, so one left in progress in an earlier turn does not move forever.
export interface TodoCard {
  title: string;
  items: { key: string; text: string; status: TodoStatus }[];
  status?: ToolStatus; statusText?: string;
  spinning: boolean;
}

// `detail` is the desktop's line under a file's name: its type and size. `hint` is what the desktop does with the file.
export interface FileEntry { key: string; name: string; image: boolean; detail: string; hint: string }

const DETAIL_LIMIT = 4_000;

// Stored data may hold anything: only a string is drawn.
function stringOf(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}

// "HH:mm" in the phone's own time zone; undefined for a missing or unreadable time.
function clockTime(at?: string): string | undefined {
  const date = new Date(at ?? '');
  if (Number.isNaN(date.getTime())) return undefined;
  return `${String(date.getHours()).padStart(2, '0')}:${String(date.getMinutes()).padStart(2, '0')}`;
}

// Desktop DeliverySource (user-notice-line.tsx): an automation or a sub-agent; a name from outside, on one line.
function sourceOf(item: TranscriptItem): { source?: string } {
  const source = automationSourceLine(item) || oneLine(item.sourceName);
  return source ? { source } : {};
}

// Desktop attachment-state.mjs formatAttachmentSize.
function fileSize(size: number): string {
  if (size < 1024 * 1024) return `${size === 0 ? 0 : Math.max(1, Math.round(size / 1024))} KB`;
  return `${String(Math.round(size / (1024 * 1024) * 10) / 10).replace('.', ',')} MB`;
}

const FILE_TYPES: Record<string, string> = { image: 'Görsel', pdf: 'PDF', audio: 'Ses', video: 'Video' };

// Desktop user-file-line.tsx: names are the model's, drawn on one line without invisible characters; a file without an
// id or a name is left out.
function fileEntries(attachments: unknown): FileEntry[] {
  if (!Array.isArray(attachments)) return [];
  return attachments.flatMap((file) => {
    if (typeof file?.id !== 'string' || !file.id || typeof file.name !== 'string') return [];
    const type = FILE_TYPES[file.kind] ?? 'Metin';
    return [{ key: file.id, name: fileNameLine(file.name), image: file.kind === 'image',
      detail: Number.isFinite(file.size) ? `${type} · ${fileSize(file.size)}` : type,
      hint: isDirectlyOpenable(file.name, file.mime) ? 'Masaüstünde açılabilir' : 'Masaüstünde indirilebilir' }];
  });
}

// Desktop user-artifact-line.tsx: the title is the model's, plain text on one line. Null when the stored item holds neither
// a title nor a page.
function pageRow(item: TranscriptItem): Extract<ChatRow, { kind: 'page' }> | null {
  const title = oneLine(item.title);
  const attachments: unknown = item.attachments;
  const page = Array.isArray(attachments) && typeof attachments[0]?.id === 'string' ? attachments[0] as AttachmentMetadata : undefined;
  if (!title && !page) return null;
  const time = clockTime(stringOf(item.at));
  const detail = page ? [...(Number.isFinite(item.version) ? [`sürüm ${item.version}`] : []),
    ...(Number.isFinite(page.size) ? [fileSize(page.size)] : [])].join(' · ') : '';
  return { key: item.id, kind: 'page', title: title || 'Sayfa', ...(time ? { time } : {}), ...sourceOf(item), detail,
    hint: page ? 'Masaüstünde görüntülenebilir' : 'Açılacak sayfa yok' };
}

// Desktop message-parts.tsx:800-805.
function parseExitCode(code?: string): number | null {
  const value = code?.trim();
  if (!value || !/^-?\d+$/.test(value)) return null;
  const parsed = Number(value);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

// Desktop tool-activity.ts:7-12: command classification does not depend on input.
function isCommand(item: TranscriptItem): boolean {
  const suffix = (item.tool ?? '').toLowerCase().split('__').at(-1) ?? '';
  return ['bash', 'command_execution', 'exec_command'].includes(suffix);
}

// Desktop message-parts.tsx:637,827-832: errors take precedence over completion.
function toolFailed(item: TranscriptItem): boolean {
  const exitCode = isCommand(item) ? parseExitCode(item.code) : null;
  return Boolean(item.isError || (exitCode !== null && exitCode !== 0));
}

function toolStatus(item: TranscriptItem, active: boolean): ToolStatus {
  if (toolFailed(item)) return 'error';
  if (!item.completed) return active ? 'running' : 'stopped';
  return 'done';
}

// Desktop message-parts.tsx:633-644 (generic rows) and :830-832 (commands: the exit code wins).
function statusText(item: TranscriptItem, status: ToolStatus): string | undefined {
  if (status === 'running') return 'Çalışıyor';
  if (status === 'stopped') return 'Durduruldu';
  if (status !== 'error') return undefined;
  const exitCode = isCommand(item) ? parseExitCode(item.code) : null;
  return exitCode !== null && exitCode !== 0 ? `çıkış kodu ${exitCode}` : 'Hata';
}

// Desktop message-parts.tsx:605-611.
function jsonText(value: unknown): string {
  try {
    return JSON.stringify(value, null, 2) ?? String(value);
  } catch {
    return String(value);
  }
}

function toolEntry(item: TranscriptItem, active: boolean): ToolEntry {
  const rawOutput = item.output ?? '';
  // H6.3b: a readable Explore answer expands to its summary and path:line list; anything else stays the plain text.
  // H7.4a: a readable Workflow answer expands to its result and log.
  const output = isExploreTool(item.tool) && item.completed && isExploreResult(rawOutput)
    ? exploreDetailLines(rawOutput).join('\n')
    : isWorkflowTool(item.tool) && item.completed && isWorkflowResult(rawOutput)
      ? workflowDetailLines(rawOutput).join('\n') : rawOutput;
  const reason = item.code === APPROVAL_DENIED_CODE ? output.split('\n', 1)[0]?.trim() : '';
  // Desktop tool-activity.ts:7-12 and message-parts.tsx:822-824,871.
  const input = item.input !== null && typeof item.input === 'object' && !Array.isArray(item.input)
    ? item.input as Record<string, unknown> : null;
  const value = typeof input?.command === 'string' ? input.command : input?.cmd;
  const command = isCommand(item)
    && typeof value === 'string' ? value : '';
  // Desktop BashToolPanel:818: recognise the full output only after completion.
  const commandResult = command && item.completed
    ? describeCommandResult(command, output, parseExitCode(item.code), Boolean(item.isError)) : null;
  const status = toolStatus(item, active);
  const activity = toolActivity(item);
  const text = statusText(item, status);
  return {
    key: item.id, name: item.tool || 'araç', status,
    detail: output.length > DETAIL_LIMIT ? `${output.slice(0, DETAIL_LIMIT)}…` : output,
    kind: activity.kind, label: activity.label,
    ...(activity.description ? { description: activity.description } : {}),
    ...(item.input !== undefined ? { params: jsonText(item.input) } : {}),
    ...(text ? { statusText: text } : {}),
    ...(command ? { command } : {}),
    ...(commandResult ? { commandResult } : {}),
    ...(reason ? { note: reason.length > NOTE_LIMIT ? `${reason.slice(0, NOTE_LIMIT)}…` : reason } : {}),
  };
}

function todoCard(item: TranscriptItem, active: boolean): TodoCard | null {
  if (item.isError) return null;
  const todos = todoEntries(item.input);
  if (!todos) return null;
  const completed = todos.filter((todo) => todo.status === 'completed').length;
  const status = item.completed ? undefined : toolStatus(item, active);
  const text = status ? statusText(item, status) : undefined;
  return {
    title: `Görevler · ${completed}/${todos.length}`,
    items: todos.map((todo, index) => ({
      key: `${todo.content}-${index}`, status: todo.status,
      text: todo.status === 'in_progress' && todo.activeForm?.trim() ? todo.activeForm : todo.content,
    })),
    ...(status ? { status } : {}), ...(text ? { statusText: text } : {}),
    spinning: active,
  };
}

function isGivenYes(item: TranscriptItem): boolean {
  if (item.kind !== 'approval' || !item.approvalId || questionCardModel(item) || pluginInstallCardModel(item) || planApprovalModel(item)) return false;
  const card = approvalCardModel(item);
  return Boolean(card?.decision && card.accepted);
}

// What the chat screen draws: the transcript minus bookkeeping items (done
// receipts, approvals, account waits), with consecutive tool calls folded into
// one quiet line. `active` is whether the last turn is still streaming, so an
// unfinished tool without an error reads "running" live and "stopped" in history.
export function toChatRows(items: TranscriptItem[], active: boolean): ChatRow[] {
  // Desktop message-parts.tsx:1210-1223: a plan awaiting approval is shown by its approval card; the stream's own
  // ExitPlanMode call is the same plan, so that tool row is dropped.
  const planCalls = planCallIds(items);
  // Likewise a question: while its card is in the transcript, the card stands for the AskUserQuestion call.
  const questionCalls = new Set([...questionCallIds(items), ...pluginInstallCallIds(items)]);
  // Desktop :1218-1236: one task card per turn; the turn's other successful TodoWrite calls are not drawn.
  const hiddenTodos = hiddenTodoIds(items);
  const turnStart = items.findLastIndex(isTurnStart);
  const visible: IndexedItem[] = items
    .map((item, index) => ({ item, index }))
    .filter(({ item }) => !(item.kind === 'tool' && isExitPlanMode(item.tool) && item.callId && planCalls.has(item.callId)))
    .filter(({ item }) => !(item.kind === 'tool' && item.callId && questionCalls.has(item.callId)))
    .filter(({ item }) => !hiddenTodos.has(item.id))
    // A yes that was given: the command it let through is among the steps, and the line would cut their run in two.
    .filter(({ item }) => !isGivenYes(item))
    // An empty thinking item draws nothing, so it must not split a run of tools either.
    .filter(({ item }) => item.kind === 'user' || item.kind === 'text' || (item.kind === 'thinking' && Boolean(item.text?.trim()))
      || (item.kind === 'user_notice' && Boolean(stringOf(item.text)))
      || (item.kind === 'user_file' && fileEntries(item.attachments).length > 0)
      || (item.kind === 'user_artifact' && pageRow(item) !== null)
      || item.kind === 'error' || item.kind === 'stopped' || item.kind === 'tool' || (item.kind === 'approval' && Boolean(item.approvalId)));
  const rows: ChatRow[] = [];
  // Thinking and tools share a run. Unlike the desktop's (message-parts.tsx:1220-1226), a run with one tool is a group
  // too: on the phone everything between two texts is one line.
  // Desktop isGroupableTool: TodoWrite keeps its own row, so it never joins (or splits into) a group.
  const segments = segmentToolRuns(visible, (item) => (item.kind === 'tool' && !isTodoWrite(item.tool) && !questionCardModel(item) && !pluginInstallCardModel(item))
    || item.kind === 'thinking');
  for (const segment of segments) {
    if (segment.kind === 'group') {
      const group = segment.entries.map(({ item }) => item);
      const tools = group.filter((item) => item.kind === 'tool');
      // Desktop message-parts.tsx:935-939: failures count as completed in group statistics.
      const stats = toolGroupStats(tools.map((item) => toolFailed(item)
        ? { ...item, completed: true, isError: true } : item), active);
      // Desktop :944,950: a group of only commands is named "komut"; all finished reads "N komut çalıştırıldı".
      const noun = tools.every((item) => isCommand(item)) ? 'komut' : 'araç';
      // Desktop :946: the reader is still being thought at when the turn streams and the newest item is thinking.
      const last = segment.entries.at(-1)!;
      const latest = active && last.index === items.length - 1;
      const thinkingStreaming = latest && last.item.kind === 'thinking';
      const parts: GroupPart[] = group.map((item) => item.kind === 'thinking'
        ? { key: item.id, kind: 'thinking', text: item.text ?? '', streaming: thinkingStreaming && item === last.item }
        : { key: item.id, kind: 'tool', entry: toolEntry(item, active) });
      rows.push({
        key: `group-${group[0]!.id}`, kind: 'tools',
        label: noun === 'komut' && stats.done === stats.total ? `${stats.total} komut çalıştırıldı` : toolGroupLabel(stats, noun),
        entries: parts.flatMap((part) => part.kind === 'tool' ? [part.entry] : []),
        parts,
        // Desktop :943: open while a call runs, after a failure, or while thinking streams.
        open: stats.running > 0 || stats.error > 0 || thinkingStreaming,
        hasError: stats.error > 0,
        // Desktop :946: the dot closes the timeline of the newest group while it is still working.
        latest,
        activeDot: latest && (stats.running > 0 || thinkingStreaming),
      });
      continue;
    }
    const { item } = segment.entry;
    const question = questionCardModel(item);
    const install = !question ? pluginInstallCardModel(item) : null;
    const plan = !question && !install && item.kind === 'approval' ? planApprovalModel(item) : null;
    const card = !question && !install && !plan && item.kind === 'approval' ? approvalCardModel(item) : null;
    // Desktop passes the card `sending && latest`: only the streaming turn's card is live.
    const todo = item.kind === 'tool' && isTodoWrite(item.tool) ? todoCard(item, active && segment.entry.index > turnStart) : null;
    if (question) rows.push({ key: item.id, kind: 'question', card: question });
    else if (install) rows.push({ key: item.id, kind: 'plugin_install', card: install });
    else if (plan) rows.push({ key: item.id, kind: 'plan', card: plan });
    else if (todo) rows.push({ key: item.id, kind: 'todo', card: todo });
    else if (card) rows.push({ key: item.id, kind: 'approval', card });
    else if (item.kind === 'tool') rows.push({ key: item.id, kind: 'tool', entry: toolEntry(item, active) });
    else if (item.kind === 'thinking' && item.text?.trim()) {
      // Desktop message-parts.tsx:1233-1235.
      rows.push({ key: item.id, kind: 'thinking', text: item.text, streaming: active && segment.entry.index === items.length - 1 });
    } else if (item.kind === 'user_notice') {
      const time = clockTime(stringOf(item.at));
      const title = stringOf(item.title);
      rows.push({ key: item.id, kind: 'notice', text: stringOf(item.text), ...(title ? { title } : {}), ...(time ? { time } : {}), ...sourceOf(item) });
    } else if (item.kind === 'user_file') {
      const time = clockTime(stringOf(item.at));
      const caption = oneLine(item.caption);
      rows.push({ key: item.id, kind: 'files', ...(caption ? { caption } : {}), ...(time ? { time } : {}), ...sourceOf(item), files: fileEntries(item.attachments) });
    } else if (item.kind === 'user_artifact') {
      rows.push(pageRow(item)!);
    } else if (item.text?.trim()) {
      rows.push({ key: item.id, kind: item.kind as 'user' | 'text' | 'error' | 'stopped', text: item.text,
        ...(item.kind === 'user' && item.attachments?.length ? { attachments: item.attachments } : {}),
        ...(autoResumeKindOf(item) ? { autoResume: true as const } : {}),
        ...(item.kind === 'text' ? sourceOf(item) : {}) });
    }
  }
  // Desktop message-parts.tsx:1164,1208: only the newest turn's last done report.
  // A new user/room turn hides the previous report even before its own done arrives.
  const latestTurn = items.slice(items.findLastIndex((item) => item.kind === 'user' || item.kind === 'room_update') + 1);
  const done = latestTurn.findLast((item) => item.kind === 'done');
  const usage = contextUsageOf(done);
  if (done && usage) rows.push({ key: `context-${done.id}`, kind: 'context', usage });
  return rows;
}
