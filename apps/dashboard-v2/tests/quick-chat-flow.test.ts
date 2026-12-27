import { createQuickChatHandoff, canShowQuickChatLiveVoice, claimQuickChatLiveVoiceStart,
  quickChatSubmissionForDraft, resolveQuickChatTarget, runQuickChatHandoff, sendQuickChatDraft } from "@/lib/quick-chat-flow";
import { listenForQuickChatEvents, runQuickChatSettingsHandoff } from "@/lib/quick-chat-events";
import { runAfterDirtyEditorApproval } from "@/components/app/app-dirty-guard";
import type { ChatTarget } from "@/components/app/model-picker";

const mocks = vi.hoisted(() => ({
  listen: vi.fn(),
  listeners: new Map<string, (event: { payload: unknown }) => void>(),
}));

vi.mock("@tauri-apps/api/event", () => ({ listen: mocks.listen }));

describe("Quick Chat handoff", () => {
  beforeEach(() => {
    mocks.listen.mockReset();
    mocks.listeners.clear();
    mocks.listen.mockImplementation(async (event: string, handler: (event: { payload: unknown }) => void) => {
      mocks.listeners.set(event, handler);
      return () => mocks.listeners.delete(event);
    });
  });

  it("opens a separate new-chat draft with the selected target", () => {
    const target: ChatTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    const handoff = createQuickChatHandoff({ text: "Send this", target, approvalMode: "full_auto" }, 12);

    expect(handoff.route).toEqual({ page: "chat", sessionId: null, draftId: 12 });
    expect(handoff.submission).toEqual({ id: 12, text: "Send this", target, approvalMode: "full_auto" });
  });

  it("carries a live voice intent into a separate new-chat draft", () => {
    const target: ChatTarget = { kind: "agent", agent: { id: "agent-a" } } as ChatTarget;
    const handoff = createQuickChatHandoff({ text: "", target, liveVoice: true }, 18);

    expect(handoff.route).toEqual({ page: "chat", sessionId: null, draftId: 18 });
    expect(handoff.submission).toEqual({ id: 18, text: "", target, liveVoice: true });
  });

  it("uses the Quick Chat draft handoff for project chats and keeps the project target", () => {
    const target: ChatTarget = { kind: "brand", brand: "codex", model: "selected-model" };
    const submission = { text: "Project prompt", target, chatProjectId: 7 };
    const onAccepted = vi.fn();
    const send = vi.fn();

    const accepted = runQuickChatHandoff(submission, -7, (_route, action) => { action(); return true; }, (handoff) => {
      onAccepted(handoff);
      sendQuickChatDraft(handoff.submission.text, true, send);
    }, vi.fn());

    expect(accepted).toBe(true);
    expect(onAccepted).toHaveBeenCalledWith({
      route: { page: "chat", sessionId: null, draftId: -7 },
      submission: { id: -7, text: "Project prompt", target, chatProjectId: 7 },
    });
    expect(send).toHaveBeenCalledWith("Project prompt");
  });

  it("only provides a project handoff to its own draft", () => {
    const submission = {
      id: -7,
      text: "Project prompt",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
      chatProjectId: 7,
    };

    expect(quickChatSubmissionForDraft(submission, -7)).toBe(submission);
    expect(quickChatSubmissionForDraft(submission, 8)).toBeNull();
    expect(quickChatSubmissionForDraft(submission, undefined)).toBeNull();
  });

  it("keeps a project draft in place when a dirty-editor leave is rejected", () => {
    const submission = {
      text: "Project prompt",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
      chatProjectId: 7,
    };
    const onAccepted = vi.fn();
    const restoreComposer = vi.fn();

    const accepted = runQuickChatHandoff(submission, -7,
      (_route, action) => runAfterDirtyEditorApproval(true, () => false, action),
      onAccepted, () => restoreComposer(submission));

    expect(accepted).toBe(false);
    expect(onAccepted).not.toHaveBeenCalled();
    expect(restoreComposer).toHaveBeenCalledWith(submission);
  });

  it("routes the native Quick Chat event to a new draft and sends through the normal callback", async () => {
    const target: ChatTarget = { kind: "brand", brand: "claude", accountId: "account-a" };
    const navigate = vi.fn();
    const send = vi.fn();
    const unsubscribe = await listenForQuickChatEvents({ current: (payload) => {
      const handoff = createQuickChatHandoff(payload, 14);
      navigate(handoff.route, handoff.submission);
      sendQuickChatDraft(handoff.submission.text, true, send);
    } }, () => {});

    mocks.listeners.get("quick-chat-submit")?.({ payload: { text: "Start separately", target } });

    expect(navigate).toHaveBeenCalledWith(
      { page: "chat", sessionId: null, draftId: 14 },
      { id: 14, text: "Start separately", target },
    );
    expect(send).toHaveBeenCalledWith("Start separately");
    unsubscribe();
    expect(mocks.listeners.has("quick-chat-submit")).toBe(false);
  });

  it("accepts an empty voice-only native submission", async () => {
    const target: ChatTarget = { kind: "brand", brand: "codex" };
    const receive = vi.fn();
    await listenForQuickChatEvents({ current: receive }, vi.fn());

    mocks.listeners.get("quick-chat-submit")?.({ payload: { text: "", target, liveVoice: true } });

    expect(receive).toHaveBeenCalledWith({ text: "", target, liveVoice: true });
  });

  it("sends the initial draft through the supplied ChatScreen send callback once ready", () => {
    const send = vi.fn();

    expect(sendQuickChatDraft("  Send this  ", true, send)).toBe(true);
    expect(send).toHaveBeenCalledTimes(1);
    expect(send).toHaveBeenCalledWith("Send this");
  });

  it("keeps one submit listener and calls the latest approval callback", async () => {
    const previousCallback = vi.fn();
    const latestCallback = vi.fn();
    const callbackRef = { current: previousCallback };
    await listenForQuickChatEvents(callbackRef, vi.fn());

    callbackRef.current = latestCallback;
    mocks.listeners.get("quick-chat-submit")?.({
      payload: { text: "Send during callback change", target: { kind: "brand", brand: "codex" } },
    });

    expect(mocks.listen.mock.calls.filter(([event]) => event === "quick-chat-submit")).toHaveLength(1);
    expect(previousCallback).not.toHaveBeenCalled();
    expect(latestCallback).toHaveBeenCalledWith({
      text: "Send during callback change",
      target: { kind: "brand", brand: "codex" },
    });
  });

  it("waits for a usable target and ignores an empty draft", () => {
    const send = vi.fn();

    expect(sendQuickChatDraft("Send this", false, send)).toBe(false);
    expect(sendQuickChatDraft("  ", true, send)).toBe(false);
    expect(send).not.toHaveBeenCalled();
  });

  it("does not submit or start live voice when a dirty editor leave is rejected and restores the panel draft", () => {
    const submission = {
      text: "Keep this draft",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
      liveVoice: true,
    };
    const onAccepted = vi.fn();
    const restorePanel = vi.fn();
    const startLiveVoice = vi.fn();
    const accepted = runQuickChatHandoff(submission, 19,
      (_route, action) => runAfterDirtyEditorApproval(true, () => false, action),
      (handoff) => {
        onAccepted(handoff);
        if (handoff.submission.liveVoice) startLiveVoice();
      },
      () => restorePanel(submission));

    expect(accepted).toBe(false);
    expect(onAccepted).not.toHaveBeenCalled();
    expect(startLiveVoice).not.toHaveBeenCalled();
    expect(restorePanel).toHaveBeenCalledWith(submission);
  });

  it("approves a dirty editor leave before handing the draft to normal send", () => {
    const submission = {
      text: "Send after approval",
      target: { kind: "brand", brand: "claude" } as ChatTarget,
    };
    const send = vi.fn();
    const accepted = runQuickChatHandoff(submission, 20,
      (_route, action) => runAfterDirtyEditorApproval(true, () => true, action),
      (handoff) => { sendQuickChatDraft(handoff.submission.text, true, send); },
      vi.fn());

    expect(accepted).toBe(true);
    expect(send).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledWith("Send after approval");
  });

  it("shows the live voice action only when speech is supported, a target is selected, and text is empty", () => {
    const target: ChatTarget = { kind: "brand", brand: "codex" };

    expect(canShowQuickChatLiveVoice(true, target, "")).toBe(true);
    expect(canShowQuickChatLiveVoice(false, target, "")).toBe(false);
    expect(canShowQuickChatLiveVoice(null, target, "")).toBe(false);
    expect(canShowQuickChatLiveVoice(true, null, "")).toBe(false);
    expect(canShowQuickChatLiveVoice(true, target, "typed text")).toBe(false);
  });

  it("does not carry the Quick Chat target into another conversation", () => {
    const quickChatTarget: ChatTarget = { kind: "brand", brand: "codex" };
    const currentTarget: ChatTarget = { kind: "brand", brand: "claude" };

    expect(resolveQuickChatTarget(true, quickChatTarget, currentTarget)).toBe(quickChatTarget);
    expect(resolveQuickChatTarget(false, quickChatTarget, currentTarget)).toBe(currentTarget);
  });

  it("claims a live voice auto-start once for the handoff", () => {
    const started = new Set<number>();
    const submission = {
      id: 21,
      text: "",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
      liveVoice: true,
    };

    expect(claimQuickChatLiveVoiceStart(started, submission, true, true)).toBe(true);
    expect(claimQuickChatLiveVoiceStart(started, submission, true, true)).toBe(false);
    expect(claimQuickChatLiveVoiceStart(new Set(), submission, false, true)).toBe(false);
    expect(claimQuickChatLiveVoiceStart(new Set(), submission, true, false)).toBe(false);
    expect(claimQuickChatLiveVoiceStart(new Set(), null, true, true)).toBe(false);
  });

  it("hides Quick Chat before opening account settings", async () => {
    const calls: string[] = [];
    const onOpenSettings = () => {
      void runQuickChatSettingsHandoff(async () => { calls.push("hide-panel-and-focus-main"); }, () => {
        calls.push("open-account-settings");
      });
    };
    await listenForQuickChatEvents({ current: vi.fn() }, onOpenSettings);

    mocks.listeners.get("quick-chat-open-settings")?.({ payload: null });
    await Promise.resolve();

    expect(calls).toEqual(["hide-panel-and-focus-main", "open-account-settings"]);
  });
});
