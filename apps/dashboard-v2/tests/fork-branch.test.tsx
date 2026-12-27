import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { ChatMessages } from "@/components/app/chat-messages";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { MAX_CONTEXT_CHARS, contextTruncation } from "@/lib/chat-session-context.mjs";
import { forkAnchorOf, type TranscriptItem } from "@/lib/transcript";
import { forkAnchorFor, forkTruncationNoticeVisible } from "@/lib/chat-fork";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

let root: Root | undefined;
let container: HTMLDivElement;
afterEach(async () => { if (root) await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });

const noSubagents: ChatSubagentsResponse = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
const items: TranscriptItem[] = [
  { id: "u1", kind: "user", text: "ilk soru" }, { id: "a1", kind: "text", text: "ilk yanıt" },
  { id: "u2", kind: "user", text: "ikinci soru" }, { id: "a2", kind: "text", text: "ikinci yanıt" },
];

function mount(props: Partial<React.ComponentProps<typeof ChatMessages>>) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<ChatMessages items={items} loading={false} sending={false} approvalPending={[]}
    assistant={{ label: "Claude" }} canRetry={false} canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} {...props} />));
}
const click = (element: Element | null) => { act(() => element?.dispatchEvent(new MouseEvent("click", { bubbles: true }))); };

it("branches from a turn with the conversation up to and including its answer, unchanged", () => {
  const onForkBranch = vi.fn();
  mount({ onForkBranch });
  const buttons = container.querySelectorAll('[aria-label="Buradan dallan"]');
  expect(buttons).toHaveLength(2);
  click(buttons[0]);
  expect(onForkBranch).toHaveBeenCalledWith(items.slice(0, 2));
  click(buttons[1]);
  expect(onForkBranch).toHaveBeenLastCalledWith(items);
});

it("keeps edit-and-resend and branch as two separately named actions", () => {
  mount({ onForkBranch: vi.fn() });
  expect(container.querySelector('[aria-label="Düzenle ve yeniden gönder"]')).not.toBeNull();
  expect(container.querySelector('[aria-label="Buradan dallan"]')).not.toBeNull();
});

it("offers no branch while the chat cannot be edited", () => {
  mount({ onForkBranch: vi.fn(), canEditMessages: false });
  expect(container.querySelector('[aria-label="Buradan dallan"]')).toBeNull();
});

it("shows the fork notice under the history only when there is one", () => {
  mount({ forkNotice: "Uzun geçmiş kısaltıldı: test" });
  expect(container.querySelector('[role="status"]')?.textContent).toBe("Uzun geçmiş kısaltıldı: test");
  act(() => root?.unmount());
  document.body.innerHTML = "";
  mount({ forkNotice: null });
  expect(container.textContent).not.toContain("Uzun geçmiş");
});

it("tells when the fork history is longer than what the first turn carries", () => {
  expect(contextTruncation(items)).toMatchObject({ truncated: false });
  const long: TranscriptItem[] = [{ id: "u", kind: "user", text: "x".repeat(MAX_CONTEXT_CHARS) }, { id: "a", kind: "text", text: "yanıt" }];
  const result = contextTruncation(long);
  expect(result.truncated).toBe(true);
  expect(result.kept).toBe(MAX_CONTEXT_CHARS);
  expect(result.total).toBeGreaterThan(MAX_CONTEXT_CHARS);
});

// H2.8c: the items a branch is seeded with end at its branch point, so the anchor of the done that ends them is
// the point the gateway branches the parent's session at.
it("seeds edit and branch with items that end at the right turn's anchor", () => {
  const anchored: TranscriptItem[] = [
    { id: "u1", kind: "user", text: "ilk soru" }, { id: "a1", kind: "text", text: "ilk yanıt" }, { id: "d1", kind: "done", forkAnchor: "a-1" },
    { id: "u2", kind: "user", text: "ikinci soru" }, { id: "a2", kind: "text", text: "ikinci yanıt" }, { id: "d2", kind: "done", forkAnchor: "a-2" },
  ];
  const onForkBranch = vi.fn();
  const onForkEdit = vi.fn();
  mount({ items: anchored, onForkBranch, onForkEdit });
  const branches = container.querySelectorAll('[aria-label="Buradan dallan"]');
  click(branches[0]);
  expect(forkAnchorOf(onForkBranch.mock.calls[0][0])).toBe("a-1");
  click(branches[1]);
  expect(forkAnchorOf(onForkBranch.mock.calls[1][0])).toBe("a-2");
  // Editing the second message branches after the first turn; editing the first has nothing before it.
  const sendEdit = (index: number) => {
    click(container.querySelectorAll('[aria-label="Düzenle ve yeniden gönder"]')[index]);
    click([...container.querySelectorAll("button")].find((button) => button.textContent?.includes("Yeni sohbette gönder")) ?? null);
  };
  sendEdit(1);
  expect(forkAnchorOf(onForkEdit.mock.calls[0][0])).toBe("a-1");
  sendEdit(0);
  expect(onForkEdit.mock.calls[1][0]).toEqual([]);
  expect(forkAnchorOf(onForkEdit.mock.calls[1][0])).toBeUndefined();
});

it("offers the real session only for a Claude or Codex parent with a provider session and an anchored branch point", () => {
  const items: TranscriptItem[] = [{ id: "u", kind: "user", text: "x" }, { id: "d", kind: "done", forkAnchor: "a-1" }];
  expect(forkAnchorFor({ brand: "claude", cli_session_id: "s-1" }, items)).toBe("a-1");
  // A Codex turn's anchor is its rollout turn id (N45).
  const codexItems: TranscriptItem[] = [items[0], { id: "d", kind: "done", forkAnchor: "01a1fe15-a7f9-76d3-991a-654ec5a0a5fc" }];
  expect(forkAnchorFor({ brand: "codex", cli_session_id: "01a1fe15-a7a7-7d62-9391-d12e25677c2c" }, codexItems)).toBe("01a1fe15-a7f9-76d3-991a-654ec5a0a5fc");
  expect(forkAnchorFor({ brand: "ollama", cli_session_id: "s-1" }, items)).toBeUndefined();
  expect(forkAnchorFor({ brand: null, cli_session_id: "s-1" }, items)).toBeUndefined();
  expect(forkAnchorFor({ brand: "claude", cli_session_id: null }, items)).toBeUndefined();
  expect(forkAnchorFor({ brand: "claude", cli_session_id: "routine-result:1" }, items)).toBeUndefined();
  expect(forkAnchorFor({ brand: "claude", cli_session_id: "s-1" }, [])).toBeUndefined();
  expect(forkAnchorFor(null, items)).toBeUndefined();
  // A native agent chat (H3.2b): only the gateway's turn id shape.
  const nativeItems: TranscriptItem[] = [items[0], { id: "d", kind: "done", forkAnchor: "turn-ap-0123456789abcdef" }];
  expect(forkAnchorFor({ brand: "deepseek", cli_session_id: "s-1" }, nativeItems)).toBe("turn-ap-0123456789abcdef");
  expect(forkAnchorFor({ brand: "deepseek", cli_session_id: "s-1" }, items)).toBeUndefined();
  // A local model's chat: only one the gateway keeps (H3.6o).
  expect(forkAnchorFor({ brand: "ollama", cli_session_id: "s-1" }, nativeItems)).toBe("turn-ap-0123456789abcdef");
  expect(forkAnchorFor({ brand: "ollama", cli_session_id: "local-ollama-1" }, nativeItems)).toBeUndefined();
});

it("shows the truncation notice only on the rebuilt path", () => {
  // Short history: never.
  expect(forkTruncationNoticeVisible(false, false, null)).toBe(false);
  // Long history, no session to offer: as before H2.8c.
  expect(forkTruncationNoticeVisible(true, false, null)).toBe(true);
  // Offered the session: hidden until the gateway answers, then only if it fell back.
  expect(forkTruncationNoticeVisible(true, true, null)).toBe(false);
  expect(forkTruncationNoticeVisible(true, true, "session")).toBe(false);
  expect(forkTruncationNoticeVisible(true, true, "rebuilt")).toBe(true);
});
