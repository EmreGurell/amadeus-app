import { memo, useId, useState } from "react";
import { ChevronDown, ChevronRight, Circle, CircleCheck, LoaderCircle } from "@/components/icons";
import {
  COMPLETED_COLLAPSE_AFTER, STATUS_LABEL, blockedText, boardCounts, groupBoardTasks, sameBoard,
  type BoardTask,
} from "@amadeus/chat-core/board-tasks";
import { agentFor } from "@/lib/brand-agent";
import type { Agent } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// The chat's shared task board, read only (H6.2d). Subjects are plain text on purpose: never markdown or HTML.

const MARKS = {
  pending: Circle, in_progress: LoaderCircle, completed: CircleCheck,
} as const;

function TaskRowView({ task, ownerName }: { task: BoardTask; ownerName: string | null }) {
  const Mark = MARKS[task.status];
  const blocked = blockedText(task);
  const form = task.status === "in_progress" ? task.activeForm : undefined;
  return <li data-board-task={task.id} data-status={task.status} className="flex min-w-0 items-start gap-2 px-1 py-1 text-[12px] leading-4">
    <Mark aria-hidden="true" size={14} strokeWidth={1.5}
      className={`mt-px shrink-0 ${task.status === "completed" ? "text-success" : task.status === "in_progress" ? "text-warning" : "text-muted-foreground"}`} />
    <span className="sr-only">{STATUS_LABEL[task.status]}: </span>
    <span className="min-w-0 flex-1">
      <span title={task.subject} className={`block truncate ${task.status === "completed" ? "text-muted-foreground" : "text-foreground"}`}>{task.subject}</span>
      {form && <span title={form} className="block truncate text-[12px] text-muted-foreground">{form}</span>}
      {blocked && <span className="block truncate text-[12px] text-muted-foreground">{blocked}</span>}
    </span>
    {ownerName && <span title={ownerName} className="max-w-[40%] shrink-0 truncate text-[12px] text-muted-foreground">{ownerName}</span>}
  </li>;
}

// A poll that brings the same task again does not draw its row again.
const TaskRow = memo(TaskRowView, (before, after) => before.ownerName === after.ownerName && sameBoard([before.task], [after.task]));

export function BoardTasksSection({ tasks, agents }: { tasks: readonly BoardTask[] | undefined; agents: Agent[] }) {
  const [expanded, setExpanded] = useState(false);
  const listId = useId();
  if (!tasks || tasks.length === 0) return null;
  const { done, total } = boardCounts(tasks);
  const { inProgress, pending, completed } = groupBoardTasks(tasks);
  const collapsible = completed.length > COMPLETED_COLLAPSE_AFTER;
  const showCompleted = !collapsible || expanded;
  const rows = (list: BoardTask[]) => list.map((task) => <TaskRow key={task.id} task={task}
    ownerName={task.owner ? agentFor(agents, task.owner).name : null} />);
  return <section aria-labelledby={`${listId}-heading`} data-board-tasks="" className="mb-5">
    <h3 id={`${listId}-heading`} className="mb-2 text-[12px] text-muted-foreground">{t("Görevler · {done}/{total}", { done, total })}</h3>
    <div className="max-h-64 overflow-y-auto">
      <ul id={listId} className="space-y-0.5">
        {rows(inProgress)}
        {rows(pending)}
        {showCompleted && rows(completed)}
      </ul>
      {collapsible && <button type="button" aria-expanded={expanded} aria-controls={listId}
        onClick={() => setExpanded((open) => !open)}
        className="mt-1 flex h-7 items-center gap-1 px-1 text-[12px] text-muted-foreground hover:text-foreground">
        {expanded ? <ChevronDown aria-hidden="true" size={14} strokeWidth={1.5} /> : <ChevronRight aria-hidden="true" size={14} strokeWidth={1.5} />}
        {t("Tamamlananlar · {completedLength}", { completedLength: completed.length })}
      </button>}
    </div>
  </section>;
}
