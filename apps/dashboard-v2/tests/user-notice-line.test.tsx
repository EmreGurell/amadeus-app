// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatMessages } from "@/components/app/chat-messages";
import type { AssistantIdentity } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type StreamEvent, type TranscriptItem, type TranscriptState } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));

// H7.3a-2: the model's notice to the person (NotifyUser) is a line of its own under the turn that sent it.

const AT = "2026-12-09T10:05:00Z";
const CLOCK = new Intl.DateTimeFormat("tr-TR", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(AT));
const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

function noticeTurn(): TranscriptState {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "derle" });
  state = event(state, "turn:t1:1", { type: "text", delta: "Başlıyorum" });
  state = event(state, "turn:t1:2", { type: "user_notice", id: "ntc_1", title: "Derleme", message: "Testler geçti", at: AT });
  return event(state, "turn:t1:3", { type: "user_notice", id: "ntc_2", message: "Paket hazır" });
}

let root: Root | undefined;
let container: HTMLDivElement;
afterEach(async () => { if (root) await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });

function render(items: TranscriptItem[], { live = false, assistant = { label: "Bot" } as AssistantIdentity } = {}) {
  const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
  if (!root) {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<ChatMessages items={items} loading={false} sending={live} approvalPending={[]}
    assistant={assistant} canRetry canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} onForkBranch={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />));
}
const lines = () => [...container.querySelectorAll<HTMLElement>("[data-user-notice]")];

describe("user notice line", () => {
  it.each(["claude", "codex", "openrouter"])("shows each notice of a live %s turn once, in order, with its title, text and time", (brand) => {
    render(noticeTurn().items, { live: true, assistant: { label: "Bot", brand } as AssistantIdentity });
    expect(lines()).toHaveLength(2);
    const [titled, bare] = lines();
    expect(titled!.querySelector("[data-user-notice-title]")?.textContent).toBe("Derleme");
    expect(titled!.textContent).toContain("Testler geçti");
    expect(titled!.querySelector("time")?.textContent).toBe(CLOCK);
    expect(titled!.querySelector("time")?.getAttribute("datetime")).toBe(AT);
    expect(titled!.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
    expect(bare!.textContent).toContain("Paket hazır");
    expect(bare!.querySelector("[data-user-notice-title]")).toBeNull();
    expect(bare!.querySelector("time")).toBeNull();
    expect(container.textContent!.split("Testler geçti")).toHaveLength(2);
    expect(container.textContent).toContain("Başlıyorum");
  });

  it("shows the same lines after the chat is loaded from its saved rows", () => {
    const finished = event(noticeTurn(), "turn:t1:4", { type: "done" });
    render(fromWire(JSON.parse(JSON.stringify(toWire(finished.items)))));
    expect(lines().map((line) => line.textContent)).toEqual([expect.stringContaining("Testler geçti"), expect.stringContaining("Paket hazır")]);
    expect(lines()[0]!.querySelector("time")?.textContent).toBe(CLOCK);
    expect(container.textContent).toContain("Tur tamamlandı");
  });

  it("keeps each notice with the turn that sent it", () => {
    let state = event(noticeTurn(), "turn:t1:4", { type: "done" });
    state = transcriptReducer(state, { type: "user", id: "m2", text: "ikinci istek" });
    state = event(state, "turn:t2:1", { type: "text", delta: "ikinci yanıt" });
    render(state.items);
    const text = container.textContent!;
    expect(text.indexOf("Paket hazır")).toBeLessThan(text.indexOf("ikinci istek"));
  });

  it("shows the text as it is: no markup is interpreted", () => {
    const state = event(emptyTranscript, "n1", { type: "user_notice", id: "ntc_3", message: "<b>kalın</b> **yıldız** [x](http://example.com)", at: "bozuk" });
    render(state.items);
    expect(lines()[0]!.textContent).toContain("<b>kalın</b> **yıldız** [x](http://example.com)");
    expect(lines()[0]!.querySelector("b, strong, a, time")).toBeNull();
  });

  it.each([
    ["text: {}", { text: {} }, 0], ["text: 5", { text: 5 }, 0], ["text: null", { text: null }, 0],
    ["title: []", { text: "bitti", title: [] }, 1], ["title: {}", { text: "bitti", title: {} }, 1],
    ["no id", { id: undefined, text: "bitti" }, 1],
  ])("a malformed stored notice (%s) does not break the chat", (_name, { title, ...fields }: Record<string, unknown>, shown) => {
    const row = (kind: string, rest: object) => ({ kind, text: null, tool: null, input: null, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null, ...rest });
    const rows = [row("user", { id: "m1", text: "derle" }), row("text", { id: "t1", text: "Başlıyorum" }),
      row("user_notice", { id: "n1", input: { notice_id: "ntc_1", title }, ...fields })];
    render(fromWire(rows as never));
    expect(lines()).toHaveLength(shown);
    expect(container.textContent).toContain("Başlıyorum");
    // The line itself, also for an item that did not come through fromWire.
    render([{ id: "t1", kind: "text", text: "Başlıyorum" }, { id: "n1", kind: "user_notice", title, ...fields }] as never);
    expect(lines()).toHaveLength(shown);
    if (shown) expect(lines()[0]!.querySelector("[data-user-notice-title]")).toBeNull();
    expect(container.textContent).toContain("Başlıyorum");
  });

  it("a turn that holds only a notice draws no empty answer, and still shows that the model is thinking", () => {
    const state = event(transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "derle" }), "n1",
      { type: "user_notice", id: "ntc_4", message: "Başladı" });
    render(state.items);
    expect(lines()).toHaveLength(1);
    expect(container.textContent).not.toContain("Bot");
    render(state.items, { live: true });
    expect(lines()).toHaveLength(1);
    expect(container.querySelector("[data-turn-working]")?.textContent).toContain("Düşünüyor");
  });
});
