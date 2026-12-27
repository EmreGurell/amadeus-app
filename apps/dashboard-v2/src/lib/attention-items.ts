import type { Route } from "@/app-route-history";
import { runOutcomeLabel } from "@/components/app/automations/automation-format";
import type { ChatSession, Rule, RuleRunSummary } from "@/lib/api";
import { targetOfSessionId } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

// What this window currently knows needs the reader. It is deliberately not a complete picture:
// a source that could not be read is reported as unknown, never as "nothing pending".

export type AttentionKind = "approval" | "failure" | "review" | "running" | "unread";

// Most urgent first; also the order the groups are shown in.
export const ATTENTION_KINDS: readonly AttentionKind[] = ["approval", "failure", "review", "running", "unread"];

export interface AttentionItem {
  id: string;
  kind: AttentionKind;
  title: string;
  detail: string;
  route: Route;
}

export type SourceState<T> = { kind: "loading" } | { kind: "ready"; value: T } | { kind: "error" };

// A turn a gateway reports as waiting for a permission (GET /v1/chat/turns). Count and tool kinds only:
// the gateway never lists what is being asked, so neither does this window.
export interface RemoteApprovalTurn { target: string; targetName: string; turnId: string; sessionId: string; cliSessionId: string; brand: string; count: number }
// `unreachable` are servers that did not answer (or answered without permission counts), so their part of the list is
// unknown; `pending` are servers still being read.
export interface RemoteApprovals { turns: RemoteApprovalTurn[]; unreachable: string[]; pending: string[] }

export interface AttentionInput {
  sessions: readonly ChatSession[];
  // Chat turns this window is running, and whether each waits for a permission.
  turnStatuses: ReadonlyMap<number, { awaitingApproval: boolean; turnId?: string | null; gatewaySessionId?: string | null }>;
  streamingSessionIds: ReadonlySet<number>;
  unreadSessionIds: ReadonlySet<number>;
  activeSessionId: number | null;
  rules: SourceState<Rule[]>;
  runSummary: SourceState<RuleRunSummary>;
  memoryProposals: SourceState<readonly unknown[]>;
  remoteApprovals: SourceState<RemoteApprovals>;
}

export interface Attention {
  items: AttentionItem[];
  // Sources that failed to load: their part of the list may be missing.
  unknownSources: string[];
  loading: boolean;
}

const UNTITLED = t("Başlıksız sohbet");

function chatItems(input: AttentionInput): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const session of input.sessions) {
    const status = input.turnStatuses.get(session.id);
    const title = session.title.trim() || UNTITLED;
    const route: Route = { page: "chat", sessionId: session.id };
    const running = input.streamingSessionIds.has(session.id) || status !== undefined;
    if (status?.awaitingApproval) items.push({ id: `chat-${session.id}-approval`, kind: "approval", title, detail: t("İzin bekliyor"), route });
    else if (running) items.push({ id: `chat-${session.id}-running`, kind: "running", title, detail: t("Yanıt yazılıyor"), route });
    else if (input.unreadSessionIds.has(session.id) && session.id !== input.activeSessionId) {
      items.push({ id: `chat-${session.id}-unread`, kind: "unread", title, detail: t("Okunmamış yanıt"), route });
    }
  }
  return items;
}

// Permissions the servers (and this Mac's gateway) are waiting on, including turns started from other devices.
// A turn that matches one of this window's chats is already listed by chatItems; the rest are shown per turn.
function remoteApprovalItems(input: AttentionInput, remote: RemoteApprovals): AttentionItem[] {
  const items: AttentionItem[] = [];
  // Turns this window runs itself are told apart by the gateway's turn id, never by counting: its own chat card
  // (chatItems) is the source of truth for them, and another device's turn on the same server must stay listed.
  const ownTurns = new Set<string>();
  for (const status of input.turnStatuses.values()) {
    if (status.turnId) ownTurns.add(status.turnId);
  }
  remote.turns.forEach((turn, index) => {
    if (turn.turnId && ownTurns.has(turn.turnId)) return;
    const matches = turn.cliSessionId
      ? input.sessions.filter((row) => targetOfSessionId(row.id) === turn.target && row.cli_session_id === turn.cliSessionId && row.brand === turn.brand)
      : [];
    if (matches.length === 1) {
      const row = matches[0];
      items.push({ id: `remote-${turn.target}-${row.id}-approval`, kind: "approval", title: row.title.trim() || UNTITLED,
        detail: t("{approvalDetail} · başka cihaz", { approvalDetail: approvalDetail(turn.count) }), route: { page: "chat", sessionId: row.id } });
    } else {
      items.push({ id: `remote-${turn.target}-${turn.turnId || index}-approval`, kind: "approval", title: turn.targetName,
        detail: t("{approvalDetail} · başka cihaz", { approvalDetail: approvalDetail(turn.count) }), route: { page: "chat", sessionId: null } });
    }
  });
  return items;
}

function approvalDetail(count: number): string { return count === 1 ? t("İzin bekliyor") : t("{count} izin bekliyor", { count }); }

// A disabled rule can still hold an unhandled result: one-time rules switch themselves off when they fire, and a scheduler error disables the rule.
function automationItems(rules: Rule[], summary: RuleRunSummary): AttentionItem[] {
  const items: AttentionItem[] = [];
  for (const rule of rules) {
    const last = summary.rules[rule.id]?.last_run;
    if (!last) continue;
    const route: Route = { page: "automations", automationId: rule.id };
    if (last.classification === "failure") {
      items.push({ id: `rule-${rule.id}-failure`, kind: "failure", title: rule.name, detail: runOutcomeLabel(last), route });
    } else if (last.task_review_pending) {
      items.push({ id: `rule-${rule.id}-review`, kind: "review", title: rule.name, detail: t("İnceleme bekliyor"), route });
    }
  }
  return items;
}

export function collectAttention(input: AttentionInput): Attention {
  const items = chatItems(input);
  const unknownSources: string[] = [];
  let loading = false;
  if (input.rules.kind === "error" || input.runSummary.kind === "error") unknownSources.push(t("Otomasyonlar"));
  else if (input.rules.kind === "loading" || input.runSummary.kind === "loading") loading = true;
  else items.push(...automationItems(input.rules.value, input.runSummary.value));
  if (input.memoryProposals.kind === "error") unknownSources.push(t("Hafıza önerileri"));
  else if (input.memoryProposals.kind === "loading") loading = true;
  else if (input.memoryProposals.value.length > 0) {
    const count = input.memoryProposals.value.length;
    items.push({ id: "memory-proposals", kind: "review", title: count === 1 ? t("1 hafıza önerisi") : t("{count} hafıza önerisi", { count }),
      detail: t("Onayını bekliyor"), route: { page: "customize", tab: "memory" } });
  }
  if (input.remoteApprovals.kind === "ready") {
    items.push(...remoteApprovalItems(input, input.remoteApprovals.value));
    for (const name of input.remoteApprovals.value.unreachable) unknownSources.push(t("İzinler ({name})", { name }));
    if (input.remoteApprovals.value.pending.length > 0) loading = true;
  } else if (input.remoteApprovals.kind === "loading") loading = true;
  const rank = new Map(ATTENTION_KINDS.map((kind, index) => [kind, index]));
  // Array.prototype.sort is stable, so each group keeps the order the sources produced.
  items.sort((left, right) => rank.get(left.kind)! - rank.get(right.kind)!);
  return { items, unknownSources, loading };
}
