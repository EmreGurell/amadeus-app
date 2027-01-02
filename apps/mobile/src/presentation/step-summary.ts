import { commandResultFailed, commandResultLabel } from './command-result.ts';
import type { ChatRow, GroupPart, ToolEntry } from './chat-view-model.ts';

// What a run of steps (tools and thinking) says in the chat: one quiet line; the steps themselves open in a sheet.

const named = (entry: ToolEntry): string => (entry.description ? `${entry.label}: ${entry.description}` : entry.label);

/** The file a step reads or writes, when its input names one. */
function fileOf(entry: ToolEntry): string | undefined {
  if (entry.params === undefined || (entry.kind !== 'edit' && entry.kind !== 'read')) return undefined;
  try {
    const input = JSON.parse(entry.params) as Record<string, unknown> | null;
    const path = input?.file_path ?? input?.path ?? input?.notebook_path;
    return typeof path === 'string' && path !== '' ? path : undefined;
  } catch { return undefined; }
}

/** The step running now, or null when nothing does. */
export function runningStep(parts: readonly GroupPart[]): string | null {
  const now = parts.findLast((part) => (part.kind === 'tool' ? part.entry.status === 'running' : part.streaming));
  if (!now) return null;
  return now.kind === 'tool' ? named(now.entry) : 'Düşünüyor';
}

type StepKind = ToolEntry['kind'] | 'thinking';
const DONE: Record<StepKind, string> = {
  command: 'komut çalıştırıldı', read: 'okuma yapıldı', search: 'arama yapıldı', edit: 'dosya düzenlendi', web: 'web işlemi yapıldı',
  mcp: 'bağlı araç kullanıldı', other: 'araç kullanıldı', thinking: 'kez düşündü',
};
// What changed something first, what was only looked at after it.
const WEIGHT: readonly StepKind[] = ['edit', 'command', 'web', 'mcp', 'other', 'search', 'read', 'thinking'];
const HINTS = 3;

/** Steps of one kind, told in one line until they are opened. */
export interface StepGroup { kind: StepKind; title: string; hint: string | null; failed: string | null; running: boolean; parts: GroupPart[] }

function groupOf(kind: StepKind, parts: GroupPart[]): StepGroup {
  const entries = parts.flatMap((part) => (part.kind === 'tool' ? [part.entry] : []));
  const running = parts.some((part) => (part.kind === 'tool' ? part.entry.status === 'running' : part.streaming));
  const errors = entries.filter((entry) => entry.status === 'error').length;
  const files = new Set(entries.filter((entry) => entry.status !== 'error').map((entry) => fileOf(entry) ?? entry.key)).size;
  const reads = kind === 'read' && entries.every((entry) => entry.label === 'Dosya oku');
  const title = kind === 'thinking' ? (parts.length === 1 ? 'Düşündü' : `${parts.length} ${DONE.thinking}`)
    : kind === 'edit' && files > 0 ? `${files} ${DONE.edit}` : kind === 'edit' ? `${entries.length} düzenleme olmadı`
      : `${entries.length} ${reads ? 'dosya okundu' : DONE[kind]}`;
  // What each was for, in its own words.
  const said = [...new Set(entries.map((entry) => entry.description ?? fileOf(entry)?.split('/').at(-1) ?? entry.command?.trim().split('\n', 1)[0]).filter((words): words is string => Boolean(words)))];
  return { kind, title, hint: said.length > 0 ? said.slice(0, HINTS).join(', ') + (said.length > HINTS ? '…' : '') : null,
    failed: errors === 0 ? null : entries.length === 1 ? 'Hata' : `${errors} hata`, running, parts };
}

/** The steps by kind, in the order the kinds first came. */
export function stepGroups(parts: readonly GroupPart[]): StepGroup[] {
  const kinds = new Map<StepKind, GroupPart[]>();
  for (const part of parts) {
    const kind = part.kind === 'tool' ? part.entry.kind : 'thinking';
    kinds.set(kind, [...(kinds.get(kind) ?? []), part]);
  }
  return [...kinds].map(([kind, of]) => groupOf(kind, of));
}

/** "2 dosya düzenlendi, 4 komut çalıştırıldı"; a single step says its own name. */
export function stepSummary(parts: readonly GroupPart[]): { text: string; failed: string | null; stopped: boolean } {
  const tools = parts.flatMap((part) => (part.kind === 'tool' ? [part.entry] : []));
  const failures = tools.filter((entry) => entry.status === 'error').length;
  const failed = failures === 0 ? null : tools.length === 1 ? tools[0]!.statusText ?? 'Hata' : `${failures} hata`;
  const stopped = tools.some((entry) => entry.status === 'stopped');
  if (tools.length === 0) return { text: 'Düşündü', failed, stopped };
  if (tools.length === 1) return { text: named(tools[0]!), failed, stopped };
  const groups = stepGroups(parts).filter((group) => group.kind !== 'thinking').sort((left, right) => WEIGHT.indexOf(left.kind) - WEIGHT.indexOf(right.kind));
  return { text: groups.map((group) => group.title).join(', '), failed, stopped };
}

/** The bot's own words right above a run of steps: what the steps were for. */
export function saidAbove(rows: readonly ChatRow[], key: string): string | undefined {
  for (let at = rows.findIndex((row) => row.key === key) - 1; at >= 0; at -= 1) {
    const row = rows[at]!;
    if (row.kind === 'text') return row.source === undefined ? row.text : undefined;
    if (row.kind === 'user') return undefined;
  }
  return undefined;
}

/** The line under a step's name in the sheet. */
export function stepDetail(entry: ToolEntry): { text: string; failed: boolean } | null {
  const result = entry.commandResult ? commandResultLabel(entry.commandResult) : undefined;
  const text = [entry.description ?? fileOf(entry)?.split('/').at(-1), entry.statusText ?? undefined, result].filter(Boolean).join(' · ');
  return text ? { text, failed: entry.status === 'error' || Boolean(entry.commandResult && commandResultFailed(entry.commandResult)) } : null;
}

const WORKING: ReadonlySet<ChatRow['kind']> = new Set(['text', 'tools', 'tool', 'thinking', 'todo', 'context']);

/** Where an answer ends, with all of its text: that row carries the copy and share buttons. */
export function answerEnds(rows: readonly ChatRow[], busy: boolean): Map<string, string> {
  const ends = new Map<string, string>();
  let texts: string[] = [], last: string | null = null;
  const close = () => { if (last) ends.set(last, texts.join('\n\n')); texts = []; last = null; };
  for (const row of rows) {
    if (row.kind === 'user') close();
    else if (row.kind === 'text') { texts.push(row.text); last = row.key; }
  }
  if (!busy) close();
  return ends;
}

export type UserRow = Extract<ChatRow, { kind: 'user' | 'text' | 'error' | 'stopped' }>;

/** The question of the last answer and the row that carries its buttons; null while a turn runs, and when the last
 *  answer was nobody's question (an automation's result). */
export function retryOf(rows: readonly ChatRow[], busy: boolean): { at: string; question: UserRow } | null {
  if (busy) return null;
  const asked = rows.findLastIndex((row) => row.kind === 'user');
  const question = rows[asked];
  const end = rows.slice(asked + 1).findLast((row): row is UserRow => row.kind === 'text');
  if (question?.kind !== 'user' || !end || end.source !== undefined || question.text.trim() === '') return null;
  return { at: end.key, question };
}

/** A turn runs but its newest row does not show it. */
export function waitsQuietly(rows: readonly ChatRow[], busy: boolean): boolean {
  const last = rows.at(-1);
  if (!busy || !last) return false;
  if (last.kind === 'tools') return runningStep(last.parts) === null;
  if (last.kind === 'tool') return last.entry.status !== 'running';
  return last.kind === 'user' || (WORKING.has(last.kind) && last.kind !== 'text' && last.kind !== 'thinking');
}
