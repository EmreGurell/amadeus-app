import { useEffect, useRef } from "react";
import { useStickToBottomContext } from "use-stick-to-bottom";

// Opening a chat lands on its newest message. The history arrives after the chat mounts, so the jump
// waits for `loading` to clear and repeats once on the next frame, when the messages have been laid out.
export function WorkspaceScroll({ scope, loading }: { scope?: string; loading: boolean }) {
  const { scrollToBottom } = useStickToBottomContext();
  const jump = useRef(scrollToBottom);
  jump.current = scrollToBottom;
  useEffect(() => {
    if (!scope || loading) return;
    const toBottom = () => { void jump.current({ animation: "instant", ignoreEscapes: true }); };
    toBottom();
    const frame = requestAnimationFrame(toBottom);
    return () => cancelAnimationFrame(frame);
  }, [scope, loading]);
  return null;
}
