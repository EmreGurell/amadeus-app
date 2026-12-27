import { isMidTurnUser, type TranscriptItem } from '@amadeus/chat-core';

// TodoWrite on the phone (H2.9e): the desktop's task card (message-parts.tsx TodoToolPanel), drawn from the call's
// own input. The gateway keeps no list; the latest call is the list.
export type TodoStatus = 'completed' | 'in_progress' | 'pending';
export interface TodoEntry { content: string; status: TodoStatus; activeForm?: string }

// Desktop toolSuffix + TOOL_NAME_ALIASES: the native TodoWrite, the bridge's mcp__amadeus__TodoWrite and the
// pre-H1.2 todo_write are one tool.
export function isTodoWrite(tool?: string): boolean {
  const suffix = (tool ?? '').toLowerCase().split('__').at(-1) ?? '';
  return suffix === 'todowrite' || suffix === 'todo_write';
}

const STATUSES: readonly string[] = ['completed', 'in_progress', 'pending'];

// Desktop todoEntries: entries without text or with an unknown status are skipped; null when there is no list.
export function todoEntries(input: unknown): TodoEntry[] | null {
  const record = input !== null && typeof input === 'object' && !Array.isArray(input) ? input as Record<string, unknown> : null;
  const todos = record?.todos;
  if (!Array.isArray(todos)) return null;
  return todos.flatMap((entry): TodoEntry[] => {
    const todo = entry !== null && typeof entry === 'object' && !Array.isArray(entry) ? entry as Record<string, unknown> : null;
    if (!todo || typeof todo.content !== 'string' || !STATUSES.includes(String(todo.status))) return [];
    const activeForm = typeof todo.activeForm === 'string' ? todo.activeForm
      : typeof todo.active_form === 'string' ? todo.active_form : undefined;
    return [{ content: todo.content, status: todo.status as TodoStatus, ...(activeForm !== undefined ? { activeForm } : {}) }];
  });
}

// Desktop groupTranscriptItems (message-parts.tsx): a turn opens at a user or room item; a mid-turn user message
// (N41, chat-core isMidTurnUser: the user_message event or a stored item with input.mid_turn) belongs to the turn it
// was given to and opens none.
export function isTurnStart(item: TranscriptItem): boolean {
  return (item.kind === 'user' && !isMidTurnUser(item)) || item.kind === 'room_update';
}

// Desktop message-parts.tsx:1218-1222,1236: one card per turn - the turn's last successful call, or its first call
// while that one still runs. Every other successful call of the turn is hidden; a failed call stays an ordinary row.
// A turn starts at a user (or room) item (isTurnStart). Returns the ids to hide.
export function hiddenTodoIds(items: TranscriptItem[]): Set<string> {
  const hidden = new Set<string>();
  let turn: TranscriptItem[] = [];
  const flush = () => {
    const todos = turn.filter((item) => item.kind === 'tool' && isTodoWrite(item.tool));
    const lastSuccessful = todos.filter((item) => item.completed && !item.isError).at(-1);
    const first = todos[0];
    const firstPending = !lastSuccessful && first && !first.completed && !first.isError ? first : undefined;
    const card = (lastSuccessful ?? firstPending)?.id;
    for (const item of todos) if (!item.isError && item.id !== card) hidden.add(item.id);
    turn = [];
  };
  for (const item of items) {
    if (isTurnStart(item)) flush();
    turn.push(item);
  }
  flush();
  return hidden;
}
