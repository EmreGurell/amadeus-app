import { describe, expect, it } from "vitest";
import { collectAttention, type AttentionInput, type SourceState } from "@/lib/attention-items";
import type { ChatSession, Rule, RuleRunSummary } from "@/lib/api";

const session = (id: number, title = `Sohbet ${id}`) => ({ id, title } as ChatSession);
const rule = (id: number, name: string, enabled = true) => ({ id, name, enabled } as Rule);
const ready = <T,>(value: T): SourceState<T> => ({ kind: "ready", value });
const lastRun = (extra: Record<string, unknown>) => ({ id: 1, fired_at: "2026-10-26T10:00:00Z", origin: "schedule", outcome: "fired",
  task_id: 1, task_status: "done", task_review_pending: false, classification: "success", ...extra });
const summary = (runs: Record<number, unknown>): RuleRunSummary => ({ days: [], rules: Object.fromEntries(
  Object.entries(runs).map(([id, run]) => [id, { success: 0, failed: 0, total: 0, daily: [], last_run: run }])) } as unknown as RuleRunSummary);

const base = (extra: Partial<AttentionInput> = {}): AttentionInput => ({
  sessions: [], turnStatuses: new Map(), streamingSessionIds: new Set(), unreadSessionIds: new Set(), activeSessionId: null,
  rules: ready([]), runSummary: ready(summary({})), memoryProposals: ready([]),
  remoteApprovals: ready({ turns: [], unreachable: [], pending: [] }), ...extra,
});

describe("collectAttention", () => {
  it("reports nothing known to wait when every source is read and empty", () => {
    expect(collectAttention(base())).toEqual({ items: [], unknownSources: [], loading: false });
  });

  it("orders items by urgency: permission, failure, review, running, unread", () => {
    const result = collectAttention(base({
      sessions: [session(1), session(2), session(3), session(4)],
      turnStatuses: new Map([[1, { awaitingApproval: true }], [2, { awaitingApproval: false }]]),
      unreadSessionIds: new Set([3, 4]),
      rules: ready([rule(10, "Sabah özeti"), rule(11, "Yedek")]),
      runSummary: ready(summary({ 10: lastRun({ classification: "failure", outcome: "error" }), 11: lastRun({ task_review_pending: true, task_status: "paused" }) })),
      memoryProposals: ready([{}, {}]),
    }));
    expect(result.items.map((item) => `${item.kind}:${item.title}`)).toEqual([
      "approval:Sohbet 1", "failure:Sabah özeti", "review:Yedek", "review:2 hafıza önerisi", "running:Sohbet 2", "unread:Sohbet 3", "unread:Sohbet 4",
    ]);
  });

  it("routes each item to where it can be handled", () => {
    const result = collectAttention(base({
      sessions: [session(7)], turnStatuses: new Map([[7, { awaitingApproval: true }]]),
      rules: ready([rule(3, "Haber")]), runSummary: ready(summary({ 3: lastRun({ classification: "failure" }) })),
      memoryProposals: ready([{}]),
    }));
    expect(result.items.map((item) => item.route)).toEqual([
      { page: "chat", sessionId: 7 }, { page: "automations", automationId: 3 }, { page: "customize", tab: "memory" },
    ]);
    expect(result.items[2]!.title).toBe("1 hafıza önerisi");
  });

  it("shows a streaming chat as running, and a waiting one only as waiting", () => {
    const result = collectAttention(base({
      sessions: [session(1), session(2)], streamingSessionIds: new Set([1, 2]), turnStatuses: new Map([[2, { awaitingApproval: true }]]),
    }));
    expect(result.items.map((item) => `${item.kind}:${item.title}`)).toEqual(["approval:Sohbet 2", "running:Sohbet 1"]);
  });

  it("does not flag the open chat or a running chat as unread", () => {
    const result = collectAttention(base({
      sessions: [session(1), session(2)], unreadSessionIds: new Set([1, 2]), activeSessionId: 1, streamingSessionIds: new Set([2]),
    }));
    expect(result.items.map((item) => `${item.kind}:${item.title}`)).toEqual(["running:Sohbet 2"]);
  });

  it("ignores runs that need nothing, but keeps results of disabled automations", () => {
    const result = collectAttention(base({
      rules: ready([rule(1, "Tek seferlik", false), rule(2, "İyi"), rule(3, "Hiç çalışmadı")]),
      runSummary: ready(summary({ 1: lastRun({ classification: "failure", outcome: "error" }), 2: lastRun({}), 3: null })),
    }));
    expect(result.items.map((item) => `${item.kind}:${item.title}`)).toEqual(["failure:Tek seferlik"]);
  });

  it("names the failure the way the automations screen does", () => {
    const result = collectAttention(base({
      rules: ready([rule(1, "Rapor")]), runSummary: ready(summary({ 1: lastRun({ classification: "failure", outcome: "error" }) })),
    }));
    expect(result.items[0]!.detail).toBe("Hata");
  });

  it("falls back to a placeholder for an untitled chat", () => {
    const result = collectAttention(base({ sessions: [session(1, "  ")], turnStatuses: new Map([[1, { awaitingApproval: true }]]) }));
    expect(result.items[0]!.title).toBe("Başlıksız sohbet");
  });

  it("marks unreadable sources as unknown instead of empty, and keeps the readable ones", () => {
    const result = collectAttention(base({
      sessions: [session(1)], turnStatuses: new Map([[1, { awaitingApproval: true }]]),
      rules: { kind: "error" }, memoryProposals: { kind: "error" },
    }));
    expect(result.unknownSources).toEqual(["Otomasyonlar", "Hafıza önerileri"]);
    expect(result.items.map((item) => item.kind)).toEqual(["approval"]);
  });

  it("flags a run summary failure as unknown automations too", () => {
    expect(collectAttention(base({ runSummary: { kind: "error" } })).unknownSources).toEqual(["Otomasyonlar"]);
  });

  it("is loading while a source is still being read", () => {
    expect(collectAttention(base({ rules: { kind: "loading" } })).loading).toBe(true);
    expect(collectAttention(base({ memoryProposals: { kind: "loading" } })).loading).toBe(true);
  });

  describe("permissions waiting on a gateway", () => {
    const row = (id: number, cli: string) => ({ id, title: `Sohbet ${id}`, cli_session_id: cli, brand: "claude" } as ChatSession);
    const remote = (...turns: Array<Partial<import("@/lib/attention-items").RemoteApprovalTurn>>) => ready({
      unreachable: [], pending: [], turns: turns.map((turn) => ({ target: "local", targetName: "Bu bilgisayar", turnId: "", sessionId: "", cliSessionId: "", brand: "claude", count: 1, ...turn })) });

    it("lists a turn from another device on the chat it belongs to", () => {
      const result = collectAttention(base({ sessions: [row(7, "cli-7")], remoteApprovals: remote({ turnId: "t1", cliSessionId: "cli-7", count: 2 }) }));
      expect(result.items).toEqual([{ id: "remote-local-7-approval", kind: "approval", title: "Sohbet 7", detail: "2 izin bekliyor · başka cihaz",
        route: { page: "chat", sessionId: 7 } }]);
    });

    it("leaves out this window's own turn by its turn id, and keeps another device's turn on the same server", () => {
      const result = collectAttention(base({ sessions: [row(7, "cli-7")],
        turnStatuses: new Map([[7, { awaitingApproval: true, turnId: "mine" }]]),
        remoteApprovals: remote({ turnId: "mine", cliSessionId: "cli-7" }, { turnId: "theirs", cliSessionId: "", count: 3 }) }));
      expect(result.items.map((item) => item.id)).toEqual(["chat-7-approval", "remote-local-theirs-approval"]);
    });

    it("keeps another device's turn when this window's own waiting chat has no turn id yet", () => {
      const result = collectAttention(base({ sessions: [row(7, "")], turnStatuses: new Map([[7, { awaitingApproval: true }]]),
        remoteApprovals: remote({ turnId: "theirs" }) }));
      expect(result.items.map((item) => item.id)).toEqual(["chat-7-approval", "remote-local-theirs-approval"]);
    });

    it("shows a turn that matches no chat by its server", () => {
      const other = collectAttention(base({ remoteApprovals: remote({ turnId: "x", cliSessionId: "x", target: "srv", targetName: "Ofis", count: 3 }) }));
      expect(other.items).toEqual([{ id: "remote-srv-x-approval", kind: "approval", title: "Ofis", detail: "3 izin bekliyor · başka cihaz",
        route: { page: "chat", sessionId: null } }]);
    });

    it("reports a gateway that did not answer as an unknown source and waits while it reads", () => {
      expect(collectAttention(base({ remoteApprovals: ready({ turns: [], unreachable: ["Ofis"], pending: [] }) })).unknownSources).toEqual(["İzinler (Ofis)"]);
      expect(collectAttention(base({ remoteApprovals: { kind: "loading" } })).loading).toBe(true);
      expect(collectAttention(base({ remoteApprovals: ready({ turns: [], unreachable: [], pending: ["Ofis"] }) })).loading).toBe(true);
    });
  });
});
