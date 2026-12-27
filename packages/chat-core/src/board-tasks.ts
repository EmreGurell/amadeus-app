import { oneLine } from "./plain-text.ts";
import { t } from "./i18n.ts";

// The shared task board of a chat (H6.2c) as GET /v1/chat/subagents shows it in its optional root field "tasks".
// Read only: the clients never write it. A damaged task or field is dropped, never an error.

export type BoardTaskStatus = "pending" | "in_progress" | "completed";

export interface BoardTask {
  id: string;
  subject: string;
  status: BoardTaskStatus;
  activeForm?: string;
  owner?: string;
  blockedBy: string[];
}

export const BOARD_TASK_LIMIT = 200;
const TEXT_LIMIT = 500;
const STATUSES: readonly BoardTaskStatus[] = ["pending", "in_progress", "completed"];

function parseTask(raw: unknown): BoardTask | null {
  if (raw === null || typeof raw !== "object" || Array.isArray(raw)) return null;
  const { id, subject, status, activeForm, owner, blockedBy } = raw as Record<string, unknown>;
  const known = STATUSES.find((candidate) => candidate === status);
  if (typeof id !== "string" || !id || !known) return null;
  const text = oneLine(subject, TEXT_LIMIT);
  const form = oneLine(activeForm, TEXT_LIMIT);
  return {
    id, subject: text || t("Görev {id}", { id }), status: known,
    ...(form ? { activeForm: form } : {}),
    ...(typeof owner === "string" && owner ? { owner } : {}),
    blockedBy: Array.isArray(blockedBy) ? blockedBy.filter((blocker): blocker is string => typeof blocker === "string" && blocker !== "") : [],
  };
}

// The "tasks" field as the gateway sent it; an empty list when it is absent, not an array or holds nothing usable.
export function parseBoardTasks(raw: unknown): BoardTask[] {
  if (!Array.isArray(raw)) return [];
  const tasks: BoardTask[] = [];
  for (const entry of raw) {
    const task = parseTask(entry);
    if (task) tasks.push(task);
    if (tasks.length >= BOARD_TASK_LIMIT) break;
  }
  return tasks;
}

// Same board, field by field: a poll that brings it again keeps the old list (and its row identities).
export function sameBoard(left: readonly BoardTask[], right: readonly BoardTask[]): boolean {
  return left.length === right.length && left.every((task, index) => {
    const other = right[index]!;
    return task.id === other.id && task.subject === other.subject && task.status === other.status
      && task.activeForm === other.activeForm && task.owner === other.owner
      && task.blockedBy.length === other.blockedBy.length && task.blockedBy.every((id, at) => id === other.blockedBy[at]);
  });
}

export interface BoardGroups { inProgress: BoardTask[]; pending: BoardTask[]; completed: BoardTask[] }

// The order the person reads it in: what is going on, what waits, what is done. The gateway's order (ids ascending) holds inside each.
export function groupBoardTasks(tasks: readonly BoardTask[]): BoardGroups {
  return {
    inProgress: tasks.filter((task) => task.status === "in_progress"),
    pending: tasks.filter((task) => task.status === "pending"),
    completed: tasks.filter((task) => task.status === "completed"),
  };
}

export function boardCounts(tasks: readonly BoardTask[]): { total: number; done: number; inProgress: number } {
  const done = tasks.filter((task) => task.status === "completed").length;
  return { total: tasks.length, done, inProgress: tasks.filter((task) => task.status === "in_progress").length };
}

// "3 görev · 1 sürüyor"
export function boardSummary(tasks: readonly BoardTask[]): string {
  const { total, inProgress } = boardCounts(tasks);
  return inProgress > 0 ? t("{total} görev · {inProgress} sürüyor", { total, inProgress }) : t("{total} görev", { total });
}

// "#2 bekleniyor" for a pending task with open blockers; null otherwise.
export function blockedText(task: BoardTask): string | null {
  if (task.status !== "pending" || task.blockedBy.length === 0) return null;
  return t("{ids} bekleniyor", { ids: task.blockedBy.map((id) => `#${id}`).join(", ") });
}

export const STATUS_LABEL: Record<BoardTaskStatus, string> = { pending: t("Bekliyor"), in_progress: t("Sürüyor"), completed: t("Tamamlandı") };
export const COMPLETED_COLLAPSE_AFTER = 3;
