// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { ChatMessages } from "@/components/app/chat-messages";
import type { AssistantIdentity } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/lib/api";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null), Channel: class {} }));
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });

// The bot's browser picture stands between the messages: under the last answer that used the browser (H9.1c).
it("puts the browser picture under the last answer that used it", async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const container = document.createElement("div"); document.body.append(container);
  const root = createRoot(container);
  const tool = (id: string, name: string): TranscriptItem => ({ id, kind: "tool", tool: name, callId: id, input: { action: "read" }, output: "ok", completed: true });
  const items: TranscriptItem[] = [
    { id: "u1", kind: "user", text: "bir" }, tool("t1", "Browser"), { id: "a1", kind: "text", text: "yanıt bir" }, { id: "d1", kind: "done" },
    { id: "u2", kind: "user", text: "iki" }, tool("t2", "mcp__amadeus__BrowserAct"), { id: "a2", kind: "text", text: "yanıt iki" }, { id: "d2", kind: "done" },
    { id: "u3", kind: "user", text: "üç" }, { id: "a3", kind: "text", text: "yanıt üç" }, { id: "d3", kind: "done" },
  ];
  await act(async () => root.render(<ChatMessages items={items} loading={false} sending={false} waiting={false} approvalPending={[]}
    assistant={{ label: "Bot" } as AssistantIdentity} canRetry={false} canEditMessages={false} decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} agents={[]} subagentEvents={[]} deliveryLimitReached={false} deliveryDisabled={false}
    subagents={{ room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse}
    onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} browserCard={<i data-card="">GÖRSEL</i>} />));
  expect(container.querySelectorAll("[data-card]")).toHaveLength(1);
  const text = container.textContent ?? "";
  expect(text.indexOf("yanıt iki")).toBeLessThan(text.indexOf("GÖRSEL"));
  expect(text.indexOf("GÖRSEL")).toBeLessThan(text.indexOf("yanıt üç"));
  await act(async () => root.unmount());
  container.remove();
});
