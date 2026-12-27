// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { GroupChatScreen } from "@/components/app/group-chat-screen";

vi.mock("@/components/app/chat-screen", () => ({
  COMPOSER_CLASSES: {}, ContextBar: () => null,
  ComposerEffects: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/components/app/dictation-footer", () => ({
  DictationFooter: ({ children }: { children: (microphone: ReactNode) => ReactNode }) => <>{children(null)}</>,
}));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => vi.fn() }));
vi.mock("@/hooks/use-gateway-agents", () => ({
  useGatewayAgents: () => ({ agents: [], loading: false, error: null, retry: vi.fn() }),
}));
vi.mock("@/hooks/use-group-brand-accounts", () => ({
  useGroupBrandAccounts: () => ({ accounts: [], loading: false, error: null, retry: vi.fn() }),
  hasActiveRoomBrandAccount: () => false,
}));
vi.mock("@/hooks/use-git-status", () => ({ useGitStatus: () => ({ status: null }) }));
vi.mock("@/lib/api", () => ({
  apiJson: vi.fn(),
  apiJsonWithTimeout: vi.fn(async (_service, _method, path: string) => path.includes("/messages")
    ? { messages: [] } : { id: "group", kind: "group", status: "open", work_dir: "/workspace", participants: [] }),
}));

it("renders the open group composer without a conversation approval mode selector", async () => {
  const container = document.createElement("div"); document.body.appendChild(container);
  const root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  try {
    await act(async () => root.render(<GroupChatScreen groupId="group" projects={[]} homeDir="/home/test" userName="User"
      onDraftSent={vi.fn()} onDeleteGroup={vi.fn()} onRoomsChanged={vi.fn()} />));
    expect(container.querySelector("textarea")).not.toBeNull();
    expect(container.querySelector('textarea')?.disabled).toBe(false);
    expect(container.querySelector('button[aria-label^="İzin hazır ayarı"]')).toBeNull();
    expect(container.querySelector('button[aria-label="Onay modu"]')).toBeNull();
    expect(container.textContent).not.toContain("Benim için onayla");
  } finally { await act(async () => root.unmount()); container.remove(); }
});
