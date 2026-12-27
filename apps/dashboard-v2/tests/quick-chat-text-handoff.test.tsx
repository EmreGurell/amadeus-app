// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useQuickChatTextHandoff } from "@/hooks/use-quick-chat-text-handoff";
import type { QuickChatSubmission } from "@/lib/quick-chat-flow";
import type { ChatTarget } from "@/components/app/model-picker";

function TextHandoffHarness({
  submission,
  isQuickChatRoute,
  ready,
  editorText,
  send,
  onConsumed,
}: {
  submission: QuickChatSubmission | null;
  isQuickChatRoute: boolean;
  ready: boolean;
  editorText: string;
  send: (prompt: string) => void;
  onConsumed: (submissionId: number) => void;
}) {
  useQuickChatTextHandoff(submission, isQuickChatRoute, ready, editorText, send, onConsumed);
  return <textarea aria-label="Composer" readOnly value={editorText} />;
}

describe("Quick Chat text handoff", () => {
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

  const render = (submission: QuickChatSubmission | null, isQuickChatRoute: boolean, ready: boolean,
    editorText: string, send: (prompt: string) => void, onConsumed: (submissionId: number) => void) => root?.render(
    <TextHandoffHarness submission={submission} isQuickChatRoute={isQuickChatRoute}
      ready={ready} editorText={editorText} send={send} onConsumed={onConsumed} />,
  );

  it("does not send live voice transcription when the composer later changes", async () => {
    const submission: QuickChatSubmission = {
      id: 51,
      text: "",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
      liveVoice: true,
    };
    const send = vi.fn();
    const onConsumed = vi.fn();

    await act(async () => render(submission, true, true, "", send, onConsumed));
    await act(async () => render(submission, true, true, "partial dictated text", send, onConsumed));

    expect(send).not.toHaveBeenCalled();
    expect(onConsumed).not.toHaveBeenCalled();
  });

  it("sends the delivered Quick Chat text once even if the composer changes", async () => {
    const submission: QuickChatSubmission = {
      id: 52,
      text: "  delivered text  ",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
    };
    const send = vi.fn();
    const onConsumed = vi.fn();

    await act(async () => render(submission, true, true, submission.text, send, onConsumed));
    await act(async () => render(submission, true, true, "later composer edit", send, onConsumed));

    expect(send).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledWith("delivered text");
    expect(onConsumed).toHaveBeenCalledOnce();
    expect(onConsumed).toHaveBeenCalledWith(submission.id);
  });

  it("keeps an edited delivery in the composer when readiness arrives", async () => {
    const submission: QuickChatSubmission = {
      id: 54,
      text: "delivered text",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
    };
    const send = vi.fn();
    const onConsumed = vi.fn();

    await act(async () => render(submission, true, false, submission.text, send, onConsumed));
    await act(async () => render(submission, true, false, "edited composer text", send, onConsumed));
    await act(async () => render(submission, true, true, "edited composer text", send, onConsumed));

    expect(send).not.toHaveBeenCalled();
    expect(onConsumed).not.toHaveBeenCalled();
    expect((container.querySelector('textarea[aria-label="Composer"]') as HTMLTextAreaElement).value)
      .toBe("edited composer text");
  });

  it("sends unchanged delivery once when readiness arrives", async () => {
    const submission: QuickChatSubmission = {
      id: 55,
      text: "  delivered text  ",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
    };
    const send = vi.fn();
    const onConsumed = vi.fn();

    await act(async () => render(submission, true, false, submission.text, send, onConsumed));
    await act(async () => render(submission, true, true, submission.text, send, onConsumed));

    expect(send).toHaveBeenCalledOnce();
    expect(send).toHaveBeenCalledWith("delivered text");
    expect(onConsumed).toHaveBeenCalledOnce();
    expect(onConsumed).toHaveBeenCalledWith(submission.id);
  });

  it("abandons a pending text delivery when its Quick Chat route changes", async () => {
    const submission: QuickChatSubmission = {
      id: 53,
      text: "pending text",
      target: { kind: "brand", brand: "codex" } as ChatTarget,
    };
    const send = vi.fn();
    const onConsumed = vi.fn();

    await act(async () => render(submission, true, false, submission.text, send, onConsumed));
    await act(async () => render(submission, false, true, submission.text, send, onConsumed));
    await act(async () => render(submission, true, true, submission.text, send, onConsumed));

    expect(send).not.toHaveBeenCalled();
    expect(onConsumed).not.toHaveBeenCalled();
  });
});
