import { useEffect, useState } from "react";
import { apiJson, type Rule, type RuleRunSummary } from "@/lib/api";
import type { RemoteApprovals, RemoteApprovalTurn, SourceState } from "@/lib/attention-items";
import { knownServers, LOCAL_ENV } from "@/lib/connection-client";
import { bodylessTargetTail } from "@/lib/session-ref";
import { t } from "@amadeus/chat-core/i18n";

const REFRESH_MS = 15_000;
const LOADING = { kind: "loading" } as const;

function todayStarts(now = new Date()): number[] {
  return [new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime(),
    new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1).getTime()];
}

async function settle<T>(request: Promise<T>): Promise<SourceState<T>> {
  try {
    return { kind: "ready", value: await request };
  } catch {
    return { kind: "error" };
  }
}

interface WaitingTurn { turn_id?: string; session_id?: string; cli_session_id?: string; brand?: string; awaiting_approval?: { count?: unknown } }

// What one gateway said. `complete` is false when a turn came without a permission count (an older gateway that does
// not report it): those turns are neither "nothing waiting" nor countable, so the server is reported as unknown.
type TargetResult = { kind: "ready"; turns: RemoteApprovalTurn[]; complete: boolean } | { kind: "error" };

async function readTarget(target: string, name: string): Promise<TargetResult> {
  try {
    const list = await apiJson<WaitingTurn[]>("gateway", "GET", "/v1/chat/turns", ...bodylessTargetTail(target));
    const turns: RemoteApprovalTurn[] = [];
    let complete = true;
    for (const turn of list ?? []) {
      const count = turn.awaiting_approval?.count;
      if (typeof count !== "number" || !Number.isFinite(count) || count < 0) { complete = false; continue; }
      if (count > 0) {
        turns.push({ target, targetName: name, turnId: turn.turn_id ?? "", sessionId: turn.session_id ?? "", cliSessionId: turn.cli_session_id ?? "", brand: turn.brand ?? "", count });
      }
    }
    return { kind: "ready", turns, complete };
  } catch { return { kind: "error" }; }
}

interface Target { target: string; name: string }

// This Mac's gateway and every signed-in server.
function remoteTargets(): Target[] {
  return [{ target: LOCAL_ENV, name: t("Bu bilgisayar") },
    ...(knownServers()?.servers ?? []).filter((server) => server.signed_in).map((server) => ({ target: server.id, name: server.name }))];
}

// What is known so far: a server that has not answered yet is `pending`, one that failed or reported without counts is `unreachable`.
function deriveRemote(targets: readonly Target[], results: ReadonlyMap<string, TargetResult>): RemoteApprovals {
  const turns: RemoteApprovalTurn[] = [];
  const unreachable: string[] = [];
  const pending: string[] = [];
  for (const { target, name } of targets) {
    const result = results.get(target);
    if (!result) pending.push(name);
    else if (result.kind === "error") unreachable.push(name);
    else { turns.push(...result.turns); if (!result.complete) unreachable.push(name); }
  }
  return { turns, unreachable, pending };
}

// The sources behind the attention list that live on a server. Read while the list is open, then kept fresh.
// Every source (and every server's gateway) is published on its own as soon as it answers, so a slow or unreachable
// one never holds the others in "loading".
export function useAttentionData(open: boolean) {
  const [rules, setRules] = useState<SourceState<Rule[]>>(LOADING);
  const [runSummary, setRunSummary] = useState<SourceState<RuleRunSummary>>(LOADING);
  const [memoryProposals, setMemoryProposals] = useState<SourceState<readonly unknown[]>>(LOADING);
  const [remoteApprovals, setRemoteApprovals] = useState<SourceState<RemoteApprovals>>(LOADING);
  useEffect(() => {
    if (!open) return;
    // Reopened: what was read last time may be long out of date, so it is not shown while the new read runs.
    setRules(LOADING); setRunSummary(LOADING); setMemoryProposals(LOADING); setRemoteApprovals(LOADING);
    let active = true;
    // A read slower than the refresh interval overlaps the next one; a response never replaces a newer read of the same source.
    const counters = new Map<string, { started: number; applied: number }>();
    const publish = async <T,>(key: string, read: Promise<T>, apply: (value: T) => void) => {
      const counter = counters.get(key) ?? { started: 0, applied: 0 };
      counters.set(key, counter);
      const sequence = ++counter.started;
      const value = await read;
      if (!active || sequence < counter.applied) return;
      counter.applied = sequence;
      apply(value);
    };
    const results = new Map<string, TargetResult>();
    let targets: Target[] = [];
    const load = () => {
      void publish("rules", settle(apiJson<Rule[]>("backend", "GET", "/rules")), setRules);
      void publish("summary", settle(apiJson<RuleRunSummary>("backend", "GET", `/rules/runs/summary?${new URLSearchParams({ day_starts: todayStarts().join(",") })}`)), setRunSummary);
      void publish("memory", settle(apiJson<readonly unknown[]>("gateway", "GET", "/v1/memory/pending")), setMemoryProposals);
      const previous = targets;
      targets = remoteTargets();
      // A server that left the list forgets its answer and any read still out, so coming back it waits for a new one.
      for (const { target } of previous) {
        if (targets.some((kept) => kept.target === target)) continue;
        results.delete(target);
        const counter = counters.get(`remote:${target}`);
        if (counter) counter.applied = Infinity;
        counters.delete(`remote:${target}`);
      }
      const changed = previous.length > 0
        && (previous.length !== targets.length || previous.some(({ target }) => !targets.some((kept) => kept.target === target)));
      // Show the new membership now rather than when the next gateway answers (they may all be slow).
      if (changed) setRemoteApprovals({ kind: "ready", value: deriveRemote(targets, results) });
      for (const { target, name } of targets) {
        void publish(`remote:${target}`, readTarget(target, name), (result) => {
          if (!targets.some((current) => current.target === target)) return;
          results.set(target, result);
          setRemoteApprovals({ kind: "ready", value: deriveRemote(targets, results) });
        });
      }
    };
    load();
    const timer = window.setInterval(load, REFRESH_MS);
    return () => { active = false; window.clearInterval(timer); };
  }, [open]);
  return { rules, runSummary, memoryProposals, remoteApprovals };
}
