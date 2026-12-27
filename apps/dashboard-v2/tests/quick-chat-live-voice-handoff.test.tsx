// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useQuickChatLiveVoiceHandoff } from "@/hooks/use-quick-chat-live-voice-handoff";
import { createQuickChatHandoff, type QuickChatSubmission } from "@/lib/quick-chat-flow";
import type { ChatTarget } from "@/components/app/model-picker";

function HandoffHarness({
  submission,
  isQuickChatRoute,
  liveVoiceEnabled,
  start,
  onConsumed,
}: {
  submission: QuickChatSubmission | null;
  isQuickChatRoute: boolean;
  liveVoiceEnabled: boolean;
  start: () => unknown;
  onConsumed: (submissionId: number) => void;
}) {
  useQuickChatLiveVoiceHandoff(submission, isQuickChatRoute, liveVoiceEnabled, start, onConsumed);
  return null;
}

describe("Quick Chat live voice main window handoff", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
  });

  it("starts the new chat once, and does not restart after rerender, route change, or reload", async () => {
    const target: ChatTarget = { kind: "brand", brand: "codex" };
    const handoff = createQuickChatHandoff({ text: "", target, liveVoice: true }, 31);
    const start = vi.fn();
    const onConsumed = vi.fn();
    const render = (submission: QuickChatSubmission | null, isQuickChatRoute: boolean) => root?.render(
      <HandoffHarness submission={submission} isQuickChatRoute={isQuickChatRoute}
        liveVoiceEnabled start={start} onConsumed={onConsumed} />,
    );

    await act(async () => render(handoff.submission, true));
    expect(handoff.route).toEqual({ page: "chat", sessionId: null, draftId: 31 });
    expect(start).toHaveBeenCalledOnce();
    expect(onConsumed).toHaveBeenCalledWith(31);

    await act(async () => render(handoff.submission, true));
    await act(async () => render(handoff.submission, false));
    await act(async () => render(handoff.submission, true));
    expect(start).toHaveBeenCalledOnce();

    await act(async () => root?.unmount());
    root = createRoot(container);
    await act(async () => render(null, false));
    expect(start).toHaveBeenCalledOnce();
  });
});
