import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";
import { ChatMessages } from "@/components/app/chat-messages";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { compareProjection, projectJournalRows } from "@/lib/chat-journal-read";
import { isStreamEventAllowed } from "@/lib/chat-stream-events";
import { accountlessNoticeText, emptyTranscript, fromWire, toWire, transcriptReducer,type StreamEvent, type TranscriptItem, type TranscriptState } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

// H3.2c: a native main chat's request moved to another account.

// The gateway's own line names the accounts by id (kept for older clients and mobile); ids shaped like email
// addresses must never be drawn here: the desktop writes the line itself with the accounts' labels (L1 fix 1).
const FROM = "first.person@example.com", TO = "second.person@example.com";
const NOTICE = `Hesap değişti: ${FROM} → ${TO} (kota doldu)`;
const SHOWN = "Hesap değişti: OpenRouter hesabı 1 → OpenRouter hesabı 2 (kota doldu)";
const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

beforeEach(() => {
  resetAccountLabelsForTests([
    { id: FROM, brand: "openrouter", active: true, provider_quota_known: false },
    { id: TO, brand: "openrouter", active: true, provider_quota_known: false },
  ]);
});

function switchedTurn(from = FROM, to = TO): TranscriptItem[] {
  if (!isStreamEventAllowed("account_switch")) throw new Error("account_switch is filtered out");
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "devam" });
  state = event(state, "turn:t1:1", { type: "text", delta: "yarım ya" });
  state = event(state, "turn:t1:2", { type: "provider_retry", message: NOTICE });
  state = event(state, "turn:t1:3", { type: "account_switch", message: `Hesap değişti: ${from} → ${to} (kota doldu)`, from_account: from,
    to_account: to, error_class: "quota_exhausted" });
  state = event(state, "turn:t1:4", { type: "text", delta: "tam yanıt" });
  return event(state, "turn:t1:5", { type: "done", account: "openrouter-2" }).items;
}

let root: Root | undefined;
let container: HTMLDivElement;
afterEach(async () => { if (root) await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });

function render(items: TranscriptItem[]) {
  const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<ChatMessages items={items} loading={false} sending={false} approvalPending={[]}
    assistant={{ label: "Bot" }} canRetry canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} onForkBranch={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />));
}

describe("account switch", () => {
  it("shows one notice line in the turn, with the accounts' labels, and the answer once", () => {
    const items = switchedTurn();
    expect(items[1]).toMatchObject({ kind: "fast_warning", fromAccount: FROM, toAccount: TO, errorClass: "quota_exhausted" });
    render(items);
    const text = container.textContent ?? "";
    expect(text).toContain(SHOWN);
    expect(text.split(SHOWN)).toHaveLength(2);
    expect(text).not.toContain(FROM);
    expect(text).not.toContain(TO);
    expect(text).not.toContain("yarım ya");
    expect(text.indexOf(SHOWN)).toBeLessThan(text.indexOf("tam yanıt"));
    expect(container.querySelector('[role="alert"]')).toBeNull();
  });

  it("names no account for ids the account list does not hold", () => {
    render(switchedTurn("gone.one@example.com", "gone.two@example.com"));
    const line = container.querySelector("[data-account-switch]")?.textContent;
    expect(line).toBe("Hesap değişti (kota doldu)");
    expect(container.textContent).not.toContain("@example.com");
  });

  const journalRow = (() => {
    let seq = 0;
    return (kind: string, extra: Record<string, unknown>) => ({ session_id: "chat-1", fence: 1, ts: 0, epoch: 1, seq: ++seq, kind, ...extra });
  })();
  const journal = (notice: Record<string, unknown>) => fromWire(projectJournalRows([
    journalRow("user_message", { client_message_id: "m1", turn_id: "t1", data: { text: "devam" } }),
    journalRow("item", { item_id: "turn:t1:1", revision: 1, turn_id: "t1", data: { type: "text", status: "completed", text: "yarım ya" } }),
    journalRow("item", { item_id: "turn:t1:1", revision: 2, turn_id: "t1", data: { type: "text", status: "canceled" } }),
    journalRow("item", { item_id: "turn:t1:2", revision: 1, turn_id: "t1", data: { type: "fast_warning", status: "completed", text: NOTICE, ...notice } }),
    journalRow("item", { item_id: "turn:t1:3", revision: 1, turn_id: "t1", data: { type: "text", status: "completed", text: "tam yanıt" } }),
  ]));

  it("reads the journal's notice row back with its accounts, drawn with their labels", () => {
    const items = journal({ input: { from_account: FROM, to_account: TO, error_class: "quota_exhausted" } });
    expect(items.map((item) => `${item.kind}:${item.text ?? ""}`)).toEqual(["user:devam", `fast_warning:${NOTICE}`, "text:tam yanıt"]);
    expect(items[1]).toMatchObject({ fromAccount: FROM, toAccount: TO, errorClass: "quota_exhausted" });
    // Saved with the chat (toWire) and read back the same.
    expect(fromWire(toWire(items))[1]).toMatchObject({ fromAccount: FROM, toAccount: TO, errorClass: "quota_exhausted" });
    render(items);
    expect(container.textContent).toContain(SHOWN);
    expect(container.textContent).not.toContain(FROM);
  });

  // Fix 2, item 2: a notice without the fields (an older record or gateway) never shows the ids its line carries.
  const SAFE = "Hesap değişti (kota doldu)";
  const expectSafe = (items: TranscriptItem[]) => {
    render(items);
    expect(container.textContent).toContain(SAFE);
    expect(container.textContent).not.toContain("@example.com");
  };
  const storedRow = (text: string) => ({ id: "n", kind: "fast_warning", text, tool: null, input: null, output: null,
    is_error: null, cost_usd: null, input_tokens: null, output_tokens: null });
  const noticeRows = (text: string) => projectJournalRows([
    journalRow("item", { item_id: "n", revision: 1, turn_id: "t1", data: { type: "fast_warning", status: "completed", text } }),
  ]);

  it("reads an older journal row without the fields as the safe line", () => {
    const items = journal({});
    expect(items[1]).toMatchObject({ kind: "fast_warning", text: SAFE });
    expect(items[1]?.fromAccount).toBeUndefined();
    expect(items[1]?.toAccount).toBeUndefined();
    expectSafe(items);
  });

  it("draws an older saved row without the fields as the safe line, and still matches the journal", () => {
    const saved = storedRow(NOTICE);
    expectSafe(fromWire([saved]));
    expect(compareProjection([saved], noticeRows(NOTICE))).toMatchObject({ equal: true });
  });

  it("draws a live switch without the fields as the safe line", () => {
    const state = event(emptyTranscript, "turn:t1:1", { type: "account_switch", message: NOTICE });
    expect(state.items[0]?.text).toBe(SAFE);
    expectSafe(state.items);
  });

  it("leaves other notices as they are", () => {
    const other = "Hızlı mod kullanılamıyor (hesap değişti: hayır)";
    render(fromWire([storedRow(other)]));
    expect(container.textContent).toContain(other);
    expect(noticeRows(other)[0]?.text).toBe(other);
  });

  it("keeps a warning without an arrow that only starts like a switch line", () => {
    const other = "Hesap değişti: bu oturumda hızlı mod kapalı";
    expect(accountlessNoticeText(other)).toBe(other);
    expect(noticeRows(other)[0]?.text).toBe(other);
    expect(journal({ text: other })[1]?.text).toBe(other);
    render(fromWire([storedRow(other)]));
    expect(container.textContent).toContain(other);
  });

  it("shows the last error of a turn no account could serve as an error always was", () => {
    const message = "openai-compat: bakiye yetersiz (HTTP 402): ...";
    let plain = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "devam" });
    plain = event(plain, "turn:t1:1", { type: "error", message, terminal: true } as StreamEvent);
    render(plain.items);
    const before = container.innerHTML;
    act(() => root?.unmount());
    document.body.innerHTML = "";
    let structured = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "devam" });
    structured = event(structured, "turn:t1:1", { type: "error", message, error_class: "payment_required", account: "openrouter-2",
      retry_at: "2026-11-29T12:00:00Z" });
    expect(structured.items[1]).toMatchObject({ errorClass: "payment_required", account: "openrouter-2" });
    render(structured.items);
    expect(container.innerHTML).toBe(before);
  });
});
