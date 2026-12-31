import type { ChatSession } from "@/lib/api";
import { emptyTranscript, type StreamEvent } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ notify: vi.fn() }));
vi.mock("@/lib/desktop-bridge", async (original) => ({ ...await original<object>(), notifyAgentNotice: mocks.notify }));

describe("the notification of a chat that waits for the person", () => {
  let stop: () => void;
  let finish: () => void;
  let send: (id: string, event: StreamEvent) => void;
  let decide: (approvalId: string) => void;
  let firstTurn: () => () => void;
  let prefs: typeof import("@/lib/notification-preferences");
  const ask = (id: string, fields: Partial<StreamEvent> = {}): StreamEvent =>
    ({ type: "approval_request", approval_id: id, tool: "mcp__amadeus__Bash", input: { command: "gizli komut" }, ...fields }) as StreamEvent;

  beforeEach(async () => {
    vi.resetModules();
    window.localStorage.clear();
    mocks.notify.mockReset().mockResolvedValue(true);
    vi.spyOn(document, "hasFocus").mockReturnValue(false);
    const manager = await import("@/lib/chat-turn-manager");
    prefs = await import("@/lib/notification-preferences");
    stop = (await import("@/lib/chat-approval-alerts")).watchWaitingChats();
    const turn = manager.createManagedChatTurn("session:7", emptyTranscript, { id: 7, title: "Paketleme" } as ChatSession, null, null);
    send = (id, event) => manager.dispatchChatTurn(turn, { type: "event", id, event });
    decide = (approvalId) => manager.dispatchChatTurn(turn, { type: "approval", approvalId, decision: "once" });
    finish = () => manager.finishChatTurn(turn);
    firstTurn = () => {
      const first = manager.createManagedChatTurn("draft:1", emptyTranscript, null, null, null);
      manager.dispatchChatTurn(first, { type: "event", id: "f1", event: ask("ap-first") });
      return () => manager.finishChatTurn(first);
    };
  });
  afterEach(() => { finish(); stop(); vi.restoreAllMocks(); });

  it("names the chat and the tool, never the command, once for each permission", () => {
    send("1", ask("ap-1"));
    send("2", { type: "text", delta: "x" } as StreamEvent);
    expect(mocks.notify.mock.calls).toEqual([["ap-1", "Paketleme", "Bot izin bekliyor: Bash", 7]]);
    decide("ap-1");
    send("3", ask("ap-2"));
    expect(mocks.notify.mock.calls.map(([id]) => id)).toEqual(["ap-1", "ap-2"]);
    expect(JSON.stringify(mocks.notify.mock.calls)).not.toContain("gizli");
  });

  it("tells of a new chat that is not saved yet, with nothing to open", () => {
    const end = firstTurn();
    expect(mocks.notify.mock.calls).toEqual([["ap-first", "Amadeus", "Bot izin bekliyor: Bash", undefined]]);
    end();
  });

  it("says a question is one", () => {
    send("1", ask("ap-q", { tool: "AskUserQuestion", kind: "question" } as Partial<StreamEvent>));
    expect(mocks.notify.mock.calls).toEqual([["ap-q", "Paketleme", "Bot sana bir soru sordu", 7]]);
  });

  it("is quiet while the person is looking, also afterwards, and when switched off", () => {
    vi.mocked(document.hasFocus).mockReturnValue(true);
    send("1", ask("ap-1"));
    vi.mocked(document.hasFocus).mockReturnValue(false);
    send("2", { type: "text", delta: "x" } as StreamEvent);
    decide("ap-1");
    prefs.updateNotificationPreferences({ subagentApproval: false });
    send("3", ask("ap-2"));
    expect(mocks.notify).not.toHaveBeenCalled();
  });
});
