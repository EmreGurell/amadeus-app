import { createElement, type KeyboardEvent, type ReactNode } from "react";
import { t } from "@amadeus/chat-core/i18n";

export interface AutomationListRow {
  id: number;
  name: string;
  targetIcon: ReactNode;
  targetLabel: string;
  targetTone?: string;
  trigger: string;
  tools: ReactNode;
  lastRun: string;
  dotTone: string;
  enabled: boolean;
  notice?: string;
  // Set up by an agent's tool call (H7.2a), not by the person.
  agentCreated?: boolean;
  // Where an agent's rule runs and when it closes (H7.2b); read only on an agentCreated row.
  agentRunsOn?: string;
  agentEnds?: string;
  // Where its result is written (H7.2d); read only on an agentCreated row.
  agentDelivers?: string;
}

function handleRowKeyDown(event: KeyboardEvent<HTMLTableRowElement>, onOpen: (id: number) => void, id: number): void {
  if (event.target !== event.currentTarget) return;
  if (event.key !== "Enter" && event.key !== " ") return;
  event.preventDefault();
  onOpen(id);
}

export function stopAutomationActionClickPropagation(event: { stopPropagation: () => void }): void {
  event.stopPropagation();
}

export function stopAutomationActionKeyPropagation(event: { key: string; stopPropagation: () => void }): void {
  if (event.key === "Enter" || event.key === " ") event.stopPropagation();
}

function textCell(className: string, children: ReactNode) {
  return createElement("td", { className }, children);
}

export function AutomationListTableBody({ rows, onOpen, renderActions }: {
  rows: AutomationListRow[];
  onOpen: (id: number) => void;
  renderActions?: (id: number) => ReactNode;
}) {
  return createElement("tbody", null, ...rows.map((row) => createElement("tr", {
    className: `cursor-pointer border-b border-[var(--customize-divider)] transition-colors hover:bg-white/[0.025] ${row.enabled ? "" : "opacity-70"}`,
    key: row.id,
    onClick: () => onOpen(row.id),
    onKeyDown: (event: KeyboardEvent<HTMLTableRowElement>) => handleRowKeyDown(event, onOpen, row.id),
    tabIndex: 0,
  },
  createElement("td", { className: "py-2.5 pl-3" },
    row.agentCreated
      ? createElement("span", { className: "flex min-w-0 items-center gap-2" },
        createElement("span", { className: "block min-w-0 truncate text-[12px] text-foreground" }, row.name),
        createElement("span", { className: "inline-flex shrink-0 items-center rounded-full border border-[var(--customize-border)] px-1.5 py-px text-[12px] text-[var(--customize-hint)]", "data-testid": "agent-created-badge" }, t("Bot kurdu")),
        row.agentRunsOn ? createElement("span", { className: "shrink-0 text-[12px] text-[var(--customize-hint)]", "data-testid": "agent-runs-on" }, row.agentRunsOn) : null,
        row.agentEnds ? createElement("span", { className: "min-w-0 truncate text-[12px] text-[var(--customize-hint)]", "data-testid": "agent-ends" }, row.agentEnds) : null,
        row.agentDelivers ? createElement("span", { className: "min-w-0 truncate text-[12px] text-[var(--customize-hint)]", "data-testid": "agent-delivers" }, row.agentDelivers) : null)
      : createElement("span", { className: "block truncate text-[12px] text-foreground" }, row.name),
    row.notice ? createElement("span", { "aria-live": "polite", className: `block truncate text-[12px] ${row.notice.startsWith(t("Hata: {apiErrorText}", { apiErrorText: "" }).trim()) ? "text-error" : "text-success"}` }, row.notice) : null,
  ),
  textCell("py-2.5", createElement("span", { className: "flex min-w-0 items-center gap-2" }, row.targetIcon, createElement("span", { className: `truncate text-[11px] ${row.targetTone ?? "text-muted-foreground"}`, title: row.targetLabel }, row.targetLabel))),
  textCell("py-2.5", createElement("span", { className: "block truncate text-[11px] text-muted-foreground" }, row.trigger)),
  textCell("py-2.5", createElement("span", { "aria-label": t("Otomasyon araçları"), className: "flex items-center gap-1" }, row.tools)),
  textCell("py-2.5", createElement("span", { className: "flex items-center gap-2 text-[11px] text-muted-foreground" }, createElement("span", { "aria-hidden": true, className: `size-1.5 shrink-0 rounded-full ${row.dotTone}` }), row.lastRun)),
  createElement("td", { className: "py-2.5 pr-2" }, renderActions?.(row.id) ?? null),
  )));
}
