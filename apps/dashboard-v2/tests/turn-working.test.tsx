/** @vitest-environment jsdom */
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ChatMessages } from "@/components/app/chat-messages";
import { AssistantTurn } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import type { TranscriptItem } from "@/lib/transcript";
import { turnWorkingLabel } from "@/lib/turn-working";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

const START = Date.parse("2026-12-05T10:00:00Z");
const user = (id: string, text: string): TranscriptItem => ({ id, kind: "user", text });
const thinking: TranscriptItem = { id: "th1", kind: "thinking", text: "Stok tablosuna bakmalıyım" };
const runningTool: TranscriptItem = { id: "tl1", kind: "tool", tool: "Bash", callId: "c1", input: { command: "ls" } };
const finishedTool: TranscriptItem = { ...runningTool, output: "a.txt", completed: true };
const text: TranscriptItem = { id: "tx1", kind: "text", text: "Özet şöyle" };
const done: TranscriptItem = { id: "d1", kind: "done" };
const approval: TranscriptItem = { id: "ap1", kind: "approval", approvalId: "a1", tool: "Bash", summary: "rm -rf build" };
const waitingAccount: TranscriptItem = { id: "wa1", kind: "waiting_account", brand: "claude" };
// What the chat's stop adds (the user_stopped event) at the end of the transcript, while the turn still sends.
const stopped: TranscriptItem = { id: "s1", kind: "stopped", text: "Durduruldu" };
const compactDivider: TranscriptItem = { id: "cp1", kind: "compact" };

describe("turnWorkingLabel", () => {
  it("names what the running turn is doing", () => {
    expect(turnWorkingLabel({ items: [], running: true })).toBe("Düşünüyor");
    expect(turnWorkingLabel({ items: [thinking], running: true })).toBe("Düşünüyor");
    expect(turnWorkingLabel({ items: [thinking, runningTool], running: true })).toBe("Çalışıyor");
    expect(turnWorkingLabel({ items: [runningTool, { ...finishedTool, id: "tl2", callId: "c2" }], running: true })).toBe("Çalışıyor");
    expect(turnWorkingLabel({ items: [finishedTool], running: true })).toBe("Düşünüyor");
    expect(turnWorkingLabel({ items: [text, user("mu", "bir de şunu ekle")], running: true })).toBe("Düşünüyor");
    // Text then more work: the turn thinks or runs a tool again.
    expect(turnWorkingLabel({ items: [text, thinking], running: true })).toBe("Düşünüyor");
    expect(turnWorkingLabel({ items: [text, runningTool], running: true })).toBe("Çalışıyor");
    expect(turnWorkingLabel({ items: [text, done], running: true, compacting: true })).toBe("Sıkıştırıyor");
    expect(turnWorkingLabel({ items: [thinking, runningTool], running: true, compacting: true })).toBe("Sıkıştırıyor");
  });

  it("shows nothing for a turn that is not running, has ended, or waits for the person or an account", () => {
    expect(turnWorkingLabel({ items: [text], running: false })).toBeNull();
    expect(turnWorkingLabel({ items: [text, done], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, stopped], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, { id: "e", kind: "error", text: "Hata" }], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, done], running: false, compacting: true })).toBeNull();
  });

  it("shows nothing while the reply text streams: the reply's caret is the sign", () => {
    expect(turnWorkingLabel({ items: [text], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [finishedTool, text], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, { id: "fw", kind: "fast_warning", text: "not" }], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [thinking, runningTool, finishedTool, text], running: true })).toBeNull();
  });

  it("shows nothing for a compaction that is over, stopped, failed or waits for an account", () => {
    expect(turnWorkingLabel({ items: [text, done, compactDivider], running: true, compacting: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, done, stopped], running: true, compacting: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, done, { id: "e", kind: "error", text: "Hata" }], running: true, compacting: true })).toBeNull();
    expect(turnWorkingLabel({ items: [text, done, waitingAccount], running: true, compacting: true })).toBeNull();
    expect(turnWorkingLabel({ items: [runningTool, approval], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [{ id: "q", kind: "approval", approvalId: "q1", tool: "AskUserQuestion" }], running: true })).toBeNull();
    expect(turnWorkingLabel({ items: [waitingAccount], running: true })).toBeNull();
  });

  it("counts only items added after the compaction began as its end", () => {
    // A compaction asked after a stopped or failed turn adds no user message: that turn's end is its last item.
    const failed: TranscriptItem = { id: "e", kind: "error", text: "Akış koptu" };
    const afterStopped = new Set([text.id, stopped.id]);
    const afterFailed = new Set([text.id, failed.id]);
    expect(turnWorkingLabel({ items: [text, stopped], running: true, compacting: true, compactStartIds: afterStopped })).toBe("Sıkıştırıyor");
    expect(turnWorkingLabel({ items: [text, failed], running: true, compacting: true, compactStartIds: afterFailed })).toBe("Sıkıştırıyor");
    expect(turnWorkingLabel({ items: [text, failed, { id: "fw", kind: "fast_warning", text: "not" }], running: true,
      compacting: true, compactStartIds: afterFailed })).toBe("Sıkıştırıyor");
    // The compaction's own stop, error, account wait or divider still ends it.
    const ownStop: TranscriptItem = { ...stopped, id: "s2" };
    expect(turnWorkingLabel({ items: [text, stopped, ownStop], running: true, compacting: true, compactStartIds: afterStopped })).toBeNull();
    expect(turnWorkingLabel({ items: [text, failed, { ...failed, id: "e2" }], running: true, compacting: true, compactStartIds: afterFailed })).toBeNull();
    expect(turnWorkingLabel({ items: [text, stopped, waitingAccount], running: true, compacting: true, compactStartIds: afterStopped })).toBeNull();
    expect(turnWorkingLabel({ items: [text, stopped, compactDivider], running: true, compacting: true, compactStartIds: afterStopped })).toBeNull();
    // Outside a compaction the ids change nothing: the stopped turn shows no indicator.
    expect(turnWorkingLabel({ items: [text, stopped], running: true, compactStartIds: afterStopped })).toBeNull();
  });

  it("comes back once the card is answered or the account wait is over", () => {
    expect(turnWorkingLabel({ items: [runningTool, { ...approval, decision: "once" }], running: true })).toBe("Düşünüyor");
    expect(turnWorkingLabel({ items: [waitingAccount, thinking], running: true })).toBe("Düşünüyor");
  });
});

let root: Root | undefined;
let container: HTMLDivElement;
const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
const indicator = () => container.querySelector<HTMLElement>("[data-turn-working]");
const indicatorLabel = () => indicator()?.querySelector('[role="status"]')?.getAttribute("aria-label");

function renderChat(items: TranscriptItem[], { sending = true, compacting = false, startedAt = START } = {}) {
  act(() => root!.render(<ChatMessages items={items} loading={false} sending={sending} compacting={compacting}
    turnStartedAt={startedAt} approvalPending={[]} assistant={{ label: "Bot" }} canRetry canEditMessages
    decideApproval={vi.fn()} onRetry={vi.fn()} onForkEdit={vi.fn()} agents={[]} subagents={noSubagents}
    subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false} onDeliverPending={vi.fn()}
    onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />));
}

describe("working indicator under the running turn", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers();
    vi.setSystemTime(START + 5_000);
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  });
  afterEach(() => {
    act(() => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    vi.useRealTimers();
  });

  it("stays for the whole turn, last in it, as the same element with a running timer", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked]);
    const first = indicator();
    expect(first).not.toBeNull();
    expect(indicatorLabel()).toBe("Düşünüyor");
    expect(first!.textContent).toContain("5 sn");

    renderChat([asked, thinking]);
    expect(indicator()).toBe(first);
    expect(indicatorLabel()).toBe("Düşünüyor");

    act(() => { vi.advanceTimersByTime(3_000); });
    renderChat([asked, thinking, runningTool]);
    expect(indicator()).toBe(first);
    expect(indicatorLabel()).toBe("Çalışıyor");
    expect(first!.textContent).toContain("8 sn");

    // Everything the turn shows sits above it.
    const body = first!.parentElement!;
    expect(body.lastElementChild).toBe(first);
    expect(body.textContent!.indexOf("Stok tablosuna")).toBeLessThan(body.textContent!.indexOf("Çalışıyor"));

    renderChat([asked, thinking, finishedTool, text, done], { sending: false });
    expect(indicator()).toBeNull();
  });

  it("goes while the reply text streams and comes back, counting from the turn's start, if the turn works again", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked, thinking, finishedTool]);
    expect(indicatorLabel()).toBe("Düşünüyor");
    expect(indicator()!.textContent).toContain("5 sn");

    renderChat([asked, thinking, finishedTool, text]);
    expect(indicator()).toBeNull();
    expect(container.textContent).toContain("Özet şöyle");

    // Seven seconds of writing later the turn runs another tool: a new indicator, its timer from the turn's start.
    act(() => { vi.advanceTimersByTime(7_000); });
    const nextTool: TranscriptItem = { ...runningTool, id: "tl3", callId: "c3" };
    renderChat([asked, thinking, finishedTool, text, nextTool]);
    expect(indicatorLabel()).toBe("Çalışıyor");
    expect(indicator()!.textContent).toContain("12 sn");
    expect(indicator()!.parentElement!.lastElementChild).toBe(indicator());

    renderChat([asked, thinking, finishedTool, text, { ...nextTool, output: "ok", completed: true }]);
    expect(indicatorLabel()).toBe("Düşünüyor");
    expect(indicator()!.textContent).toContain("12 sn");
  });

  it("goes as soon as a stop is asked: the stopped line comes while the turn still sends", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked, thinking, runningTool]);
    expect(indicatorLabel()).toBe("Çalışıyor");
    // turn.stop: stopping and the user_stopped event's stopped item together, sending until the stream ends.
    renderChat([asked, thinking, runningTool, stopped]);
    expect(indicator()).toBeNull();
    expect(container.textContent).toContain("Durduruldu");
    renderChat([asked, thinking, runningTool, stopped], { sending: false });
    expect(indicator()).toBeNull();
  });

  it("says Sıkıştırıyor under the finished chat's last turn while a compaction asked from the composer runs", () => {
    const asked = user("u1", "Stok özetini çıkar");
    const compactStart = START + 60_000;
    vi.setSystemTime(compactStart + 3_000);
    renderChat([asked, text, done], { sending: false });
    expect(indicator()).toBeNull();
    // A compact turn adds no user message: the latest turn keeps its earlier done.
    renderChat([asked, text, done], { compacting: true, startedAt: compactStart });
    expect(indicatorLabel()).toBe("Sıkıştırıyor");
    // The timer counts from the compaction's start, not the earlier turn's.
    expect(indicator()!.textContent).toContain("3 sn");
    expect(container.querySelectorAll("[data-turn-working]")).toHaveLength(1);
  });

  it("goes once the compaction's divider comes and the compaction ends", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked, text, done], { compacting: true });
    expect(indicatorLabel()).toBe("Sıkıştırıyor");
    // The compact turn stays compacting until its done; the divider already says the compaction is over.
    renderChat([asked, text, done, compactDivider], { compacting: true });
    expect(indicator()).toBeNull();
    renderChat([asked, text, done, compactDivider, { id: "d2", kind: "done" }], { sending: false });
    expect(indicator()).toBeNull();
  });

  it("goes when a compaction is stopped", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked, text, done], { compacting: true });
    expect(indicatorLabel()).toBe("Sıkıştırıyor");
    // The stop puts its stopped line at the transcript's end (the latest turn); compacting stays until the stream ends.
    renderChat([asked, text, done, stopped], { compacting: true });
    expect(indicator()).toBeNull();
    renderChat([asked, text, done, stopped], { sending: false });
    expect(indicator()).toBeNull();
  });

  it("says Sıkıştırıyor while a running turn compacts its context, then goes back to what the turn does", () => {
    const asked = user("u1", "Stok özetini çıkar");
    renderChat([asked, thinking, finishedTool]);
    const first = indicator();
    expect(indicatorLabel()).toBe("Düşünüyor");
    renderChat([asked, thinking, finishedTool], { compacting: true });
    expect(indicator()).toBe(first);
    expect(indicatorLabel()).toBe("Sıkıştırıyor");
    renderChat([asked, thinking, finishedTool, compactDivider]);
    expect(indicator()).toBe(first);
    expect(indicatorLabel()).toBe("Düşünüyor");
    renderChat([asked, thinking, finishedTool, compactDivider, text]);
    expect(indicator()).toBeNull();
  });

  it("steps aside while the turn waits for an approval, a question or an account", () => {
    const asked = user("u1", "Derleme klasörünü sil");
    renderChat([asked, runningTool, approval]);
    expect(indicator()).toBeNull();
    renderChat([asked, runningTool, { ...approval, decision: "once" }]);
    expect(indicatorLabel()).toBe("Düşünüyor");
    renderChat([asked, { id: "q", kind: "approval", approvalId: "q1", tool: "AskUserQuestion",
      input: { questions: [{ question: "Hangisi?", options: [{ label: "A" }, { label: "B" }] }] } }]);
    expect(indicator()).toBeNull();
    renderChat([asked, waitingAccount]);
    expect(indicator()).toBeNull();
  });

  it("is drawn only under the latest turn", () => {
    renderChat([user("u1", "ilk"), text, done, user("u2", "ikinci")]);
    expect(container.querySelectorAll("[data-turn-working]")).toHaveLength(1);
    const turns = container.querySelectorAll("[data-rail-turn]");
    expect(turns[0]!.querySelector("[data-turn-working]")).toBeNull();
    expect(turns[1]!.querySelector("[data-turn-working]")).not.toBeNull();
  });

  it("is not drawn by a turn that is not running (a subagent's finished or earlier turn)", () => {
    act(() => root!.render(<AssistantTurn turn={{ items: [thinking] }} assistant={{ label: "Yardımcı bot" }} sending
      latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} startedAt={START} />));
    expect(indicator()).toBeNull();
    act(() => root!.render(<AssistantTurn turn={{ items: [thinking] }} assistant={{ label: "Yardımcı bot" }} sending
      latest canRetry={false} approvalPending={[]} decideApproval={vi.fn()} startedAt={START} />));
    expect(indicatorLabel()).toBe("Düşünüyor");
  });
});
