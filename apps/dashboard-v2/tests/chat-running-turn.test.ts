import { chatHasRunningTurn } from "@/lib/chat-running-turn";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";

describe("chatHasRunningTurn", () => {
  beforeEach(() => resetSessionSlotsForTests());
  const turn = (conversation: string, state = "running") => ({ turn_id: "t", state, conversation_id: conversation });

  it("is true when the chat's gateway lists a running turn for that chat", async () => {
    expect(await chatHasRunningTurn(7, async () => [turn("chat-7")])).toBe(true);
  });

  it("is false for other chats' turns and for turns that already ended", async () => {
    expect(await chatHasRunningTurn(7, async () => [turn("chat-8"), turn("chat-7", "completed"), turn("chat-7", "failed")])).toBe(false);
  });

  it("does not block a delete when the gateway cannot be asked or answers something unexpected", async () => {
    expect(await chatHasRunningTurn(7, async () => { throw new Error("offline"); })).toBe(false);
    expect(await chatHasRunningTurn(7, async () => ({ error: "x" }))).toBe(false);
    expect(await chatHasRunningTurn(7, async () => [{ state: "running" }, null])).toBe(false);
  });

  it("asks the gateway of the server the chat lives on, and names the chat by the number that server knows", async () => {
    const remote = shellSession("srv-1", { id: 7 } as never).id;
    let asked = "";
    const running = await chatHasRunningTurn(remote, async (target) => { asked = target; return [turn("chat-7")]; });
    expect(asked).toBe("srv-1");
    expect(running).toBe(true);
  });
});
