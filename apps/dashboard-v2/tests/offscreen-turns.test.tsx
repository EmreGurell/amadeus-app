// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import path from "node:path";
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { drawAllTurns, KEEP_DRAWN_TURNS, SETTLE_MS } from "@/components/app/offscreen-turns";
import { ChatMessages } from "@/components/app/chat-messages";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true, scrollToBottom: () => {} }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div data-content="">{children}</div>,
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | undefined;
let container: HTMLDivElement;
let resize: (width: number) => void;
let height: number;

beforeEach(() => {
  vi.useFakeTimers();
  height = 240.5;
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => ({ height }) as DOMRect);
  const observers: ((width: number) => void)[] = [];
  resize = (width) => act(() => observers.forEach((notify) => notify(width)));
  vi.stubGlobal("ResizeObserver", class {
    constructor(private callback: (entries: unknown[]) => void) {}
    observe(target: Element) { if (target.hasAttribute("data-content")) observers.push((width) => this.callback([{ target, contentRect: { width } }])); }
    unobserve() {}
    disconnect() {}
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
const chat = (count: number): TranscriptItem[] => Array.from({ length: count }, (_, turn) => [
  { id: `u${turn}`, kind: "user", text: `soru ${turn}` }, { id: `a${turn}`, kind: "text", text: `yanıt ${turn}` },
] as TranscriptItem[]).flat();

function render(items: TranscriptItem[]) {
  if (!root) {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  }
  act(() => root!.render(<ChatMessages items={items} loading={false} sending={false} approvalPending={[]}
    assistant={{ label: "Claude" }} canRetry={false} canEditMessages={false} decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />));
}
const settle = () => act(() => { vi.advanceTimersByTime(SETTLE_MS); });
const skipped = () => [...container.querySelectorAll("[data-chat-turn]")].map((turn) => turn.hasAttribute("data-chat-turn-skip"));
const expected = (total: number) => Array.from({ length: total }, (_, index) => index < total - KEEP_DRAWN_TURNS);

describe("off-screen turns", () => {
  it("are drawn in full first, so the chat opens at its real bottom", () => {
    render(chat(7));
    expect(skipped()).toEqual(Array(7).fill(false));
  });

  it("may be skipped once measured, except the newest few", () => {
    render(chat(7));
    settle();
    expect(skipped()).toEqual(expected(7));
    const first = container.querySelector<HTMLElement>("[data-chat-turn-skip]")!;
    expect(first.style.getPropertyValue("--chat-turn-height")).toBe("240.5px");
  });

  it("move on as the chat grows, also while the newest answer keeps streaming", () => {
    render(chat(6));
    settle();
    render(chat(7));
    for (let token = 0; token < 4; token += 1) {
      act(() => { vi.advanceTimersByTime(SETTLE_MS / 3); });
      render(chat(7).map((item) => item.id === "a6" ? { ...item, text: "x".repeat(token + 1) } : item));
    }
    expect(skipped()).toEqual(expected(7));
  });

  it("are drawn again at once when the chat gets shorter", () => {
    render(chat(8));
    settle();
    render(chat(5));
    expect(skipped()).toEqual(expected(5));
  });

  it("keep no height measured from a hidden transcript", () => {
    height = 0;
    render(chat(7));
    settle();
    expect(skipped()).toEqual(Array(7).fill(false));
  });

  it("are drawn and measured again when the column's width changes", () => {
    render(chat(7));
    resize(900);
    settle();
    expect(skipped()).toEqual(expected(7));
    resize(900);
    expect(skipped()).toEqual(expected(7));
    resize(600);
    expect(skipped()).toEqual(Array(7).fill(false));
    height = 310;
    settle();
    expect(skipped()).toEqual(expected(7));
    expect(container.querySelector<HTMLElement>("[data-chat-turn-skip]")!.style.getPropertyValue("--chat-turn-height")).toBe("310px");
  });

  it("are all drawn for a moment when asked, for a jump to a far message", () => {
    render(chat(7));
    settle();
    const content = container.querySelector<HTMLElement>("[data-content]")!;
    drawAllTurns(content);
    expect(content.hasAttribute("data-chat-draw-all")).toBe(true);
    act(() => { vi.advanceTimersByTime(1000); });
    drawAllTurns(content);
    act(() => { vi.advanceTimersByTime(1000); });
    expect(content.hasAttribute("data-chat-draw-all")).toBe(true);
    act(() => { vi.advanceTimersByTime(1000); });
    expect(content.hasAttribute("data-chat-draw-all")).toBe(false);
  });

  // jsdom has no content-visibility: the rule itself is what keeps the hovered / focused turn's menus unclipped.
  it("are skipped by one CSS rule that spares a hovered or focused turn and a jump", () => {
    const css = readFileSync(path.resolve(__dirname, "../src/components/app/offscreen-turns.css"), "utf8").replace(/\/\*[\s\S]*?\*\//g, "");
    const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].filter((rule) => /content-visibility:\s*auto/.test(rule[2]!));
    expect(rules.map((rule) => rule[1]!.trim())).toEqual([":not([data-chat-draw-all]) > [data-chat-turn-skip]:not(:hover):not(:focus-within)"]);
    expect(css).toMatch(/contain-intrinsic-height:\s*auto var\(--chat-turn-height\)/);
  });
});
