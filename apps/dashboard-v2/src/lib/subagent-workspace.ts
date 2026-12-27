import { t } from "@amadeus/chat-core/i18n";
export type SubagentWorkspaceState = "active" | "finished" | "removed" | "broken";

// The isolated copy a sub-agent works in (H6.2b); absent when it shares the main checkout.
export interface SubagentWorkspace {
  branch: string;
  state: SubagentWorkspaceState;
  commits_ahead: number | null;
  files_changed: number | null;
  merged: boolean | null;
  commit_error?: string;
}

const STATES: readonly SubagentWorkspaceState[] = ["active", "finished", "removed", "broken"];

function count(value: unknown): number | null {
  return typeof value === "number" && Number.isInteger(value) && value >= 0 ? value : null;
}

export function parseSubagentWorkspace(value: unknown): SubagentWorkspace | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const raw = value as Record<string, unknown>;
  const state = STATES.find((candidate) => candidate === raw.state);
  if (typeof raw.branch !== "string" || !state) return undefined;
  return {
    branch: raw.branch, state, commits_ahead: count(raw.commits_ahead), files_changed: count(raw.files_changed),
    merged: typeof raw.merged === "boolean" ? raw.merged : null,
    ...(typeof raw.commit_error === "string" && raw.commit_error ? { commit_error: raw.commit_error } : {}),
  };
}

export function formatSubagentWorkspace(workspace: SubagentWorkspace): { text: string; title: string } {
  const commits = workspace.commits_ahead === null ? "" : ` · ${workspace.commits_ahead} commit`;
  let text: string;
  if (workspace.state === "removed") text = t("Ayrı kopya · temizlendi");
  else if (workspace.state === "broken") text = t("Ayrı kopya · kopyada sorun var");
  else if (workspace.merged === true) text = t("Ayrı kopya{commits} · birleştirildi", { commits });
  else if (workspace.merged === false) text = t("Ayrı kopya{commits} · birleştirilmedi", { commits });
  else text = t("Ayrı kopya{commits}", { commits });
  const title = workspace.state === "broken" && workspace.commit_error
    ? `${workspace.branch}\n${workspace.commit_error}` : workspace.branch;
  return { text, title };
}
