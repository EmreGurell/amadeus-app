// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { Conversation, ConversationContent } from "@/components/ai-elements/conversation";
import { ChatMessageRail } from "@/components/app/chat-message-rail-view";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const entries = [{ id: "a", text: "bir" }, { id: "b", text: "iki" }];

async function mount(paneWidth: number) {
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} unobserve() {} });
  const proto = HTMLElement.prototype;
  const original = Object.getOwnPropertyDescriptor(proto, "clientWidth");
  Object.defineProperty(proto, "clientWidth", { configurable: true, get() { return (this as HTMLElement).hasAttribute("data-chat-pane") ? paneWidth : 0; } });
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  await act(async () => {
    root.render(<main data-chat-pane=""><Conversation>
      <ConversationContent>{entries.map((e) => <div key={e.id} data-rail-turn={e.id}>{e.text}</div>)}</ConversationContent>
      <ChatMessageRail entries={entries} />
    </Conversation></main>);
  });
  return { host, cleanup: () => { act(() => root.unmount()); host.remove(); if (original) Object.defineProperty(proto, "clientWidth", original); else delete (proto as unknown as Record<string, unknown>).clientWidth; vi.unstubAllGlobals(); } };
}

describe("ChatMessageRail placement", () => {
  it("anchors to the chat pane, outside the clipped conversation, when the pane is wide enough", async () => {
    const { host, cleanup } = await mount(1100);
    const wrap = host.querySelector("[data-chat-message-rail]")!;
    expect(wrap).not.toBeNull();
    expect(wrap.closest("[role=log]")).toBeNull();
    expect(wrap.closest("[data-chat-pane]")).not.toBeNull();
    expect(wrap.className).toContain("left-5");
    cleanup();
  });

  it("draws every turn before it jumps, so a far message is where it was measured to be", async () => {
    const { host, cleanup } = await mount(1100);
    const scroller = host.querySelector<HTMLElement>("[role=log] > div")!;
    const content = scroller.firstElementChild as HTMLElement;
    let drawnAtScroll: boolean | undefined;
    scroller.scrollTo = (() => { drawnAtScroll = content.hasAttribute("data-chat-draw-all"); }) as typeof scroller.scrollTo;
    act(() => { host.querySelector<HTMLButtonElement>('button[aria-label="bir"]')!.click(); });
    expect(drawnAtScroll).toBe(true);
    cleanup();
  });

  it("renders nothing when the pane is narrower than 1056px", async () => {
    const { host, cleanup } = await mount(1000);
    expect(host.querySelector("[data-chat-message-rail]")).toBeNull();
    cleanup();
  });
});
