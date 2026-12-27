// Pure view logic of the chat's task board on the sub-agents screen (read only; mirrors the desktop's board-tasks-section.tsx).
import { COMPLETED_COLLAPSE_AFTER, STATUS_LABEL, blockedText, boardCounts, groupBoardTasks, sameBoard, type BoardTask, type BoardTaskStatus } from '@amadeus/chat-core';

export type BoardTone = 'running' | 'done' | 'muted';

export interface BoardRow {
  id: string;
  subject: string;
  status: BoardTaskStatus;
  statusLabel: string;
  // A shape next to the colour, so the status is not told by colour alone.
  mark: string;
  tone: BoardTone;
  activeForm: string | null;
  ownerName: string | null;
  blocked: string | null;
  // What a screen reader says for the row.
  a11yLabel: string;
}

export interface BoardView {
  heading: string;
  // In progress, pending, then the completed ones unless they are collapsed.
  rows: BoardRow[];
  // Present only when there are more than 3 completed ones.
  toggle: { label: string; expanded: boolean } | null;
}

const MARK: Record<BoardTaskStatus, { mark: string; tone: BoardTone }> = {
  pending: { mark: '○', tone: 'muted' }, in_progress: { mark: '◐', tone: 'running' }, completed: { mark: '✓', tone: 'done' },
};

export function boardRow(task: BoardTask, nameOf: (agentId: string) => string): BoardRow {
  const statusLabel = STATUS_LABEL[task.status];
  const ownerName = task.owner ? nameOf(task.owner) : null;
  const activeForm = task.status === 'in_progress' && task.activeForm ? task.activeForm : null;
  const blocked = blockedText(task);
  return {
    id: task.id, subject: task.subject, status: task.status, statusLabel, ...MARK[task.status], activeForm, ownerName, blocked,
    a11yLabel: [`${statusLabel}: ${task.subject}`, ...(activeForm ? [activeForm] : []), ...(ownerName ? [ownerName] : []), ...(blocked ? [blocked] : [])].join(', '),
  };
}

// A board and the chat it was read for. Another chat's board is never shown while the new one is still loading.
export interface ChatBoard { chat: string | null; tasks: BoardTask[] }
export const NO_TASKS: BoardTask[] = [];
export const NO_BOARD: ChatBoard = { chat: null, tasks: NO_TASKS };

export function boardOfChat(board: ChatBoard, chat: string | null): BoardTask[] {
  return board.chat === chat ? board.tasks : NO_TASKS;
}

// The same board again keeps the old object, so nothing is drawn again.
export function nextBoard(before: ChatBoard, chat: string, tasks: BoardTask[]): ChatBoard {
  return before.chat === chat && sameBoard(before.tasks, tasks) ? before : { chat, tasks };
}

// null when the chat has no task: the screen then looks as it did.
export function boardView(tasks: readonly BoardTask[], nameOf: (agentId: string) => string, expanded: boolean): BoardView | null {
  if (tasks.length === 0) return null;
  const { done, total } = boardCounts(tasks);
  const { inProgress, pending, completed } = groupBoardTasks(tasks);
  const collapsible = completed.length > COMPLETED_COLLAPSE_AFTER;
  const shown = [...inProgress, ...pending, ...(!collapsible || expanded ? completed : [])];
  return {
    heading: `Görevler · ${done}/${total}`,
    rows: shown.map((task) => boardRow(task, nameOf)),
    toggle: collapsible ? { label: `Tamamlananlar · ${completed.length}`, expanded } : null,
  };
}
