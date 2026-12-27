import { useEffect, useRef, useSyncExternalStore } from "react";
import type { ScenePlayer, SceneState } from "@/lib/ascii-scenes/player";
import { readChatBackground, subscribeChatBackground, type ChatBackgroundScene } from "@/lib/chat-background";

export function useChatBackground() {
  return useSyncExternalStore(subscribeChatBackground, readChatBackground, readChatBackground);
}

// Fills its parent, behind the parent's content; the parent has to be positioned and isolated.
// `textWidth` is the width of the centred text when the parent's own content box is wider than that.
export function ChatBackground({ working, conversation, textWidth }: Pick<SceneState, "working" | "conversation" | "textWidth">) {
  const { scene, brightness } = useChatBackground();
  if (scene === "none") return null;
  return <SceneCanvas key={scene} scene={scene} working={working} conversation={conversation}
    brightness={brightness} textWidth={textWidth} />;
}

function SceneCanvas({ scene, working, conversation, brightness, textWidth }: SceneState & { scene: ChatBackgroundScene }) {
  const canvasRef = useRef<HTMLCanvasElement>(null);
  const playerRef = useRef<ScenePlayer | null>(null);
  const stateRef = useRef<SceneState>({ working, conversation, brightness, textWidth });
  stateRef.current = { working, conversation, brightness, textWidth };

  useEffect(() => {
    let mounted = true;
    void import("@/lib/ascii-scenes/player").then(({ playScene }) => {
      if (mounted && canvasRef.current) playerRef.current = playScene(canvasRef.current, scene, () => stateRef.current);
    }).catch((error: unknown) => console.warn("Sohbet arkaplanı çizilemedi:", error));
    return () => {
      mounted = false;
      playerRef.current?.stop();
      playerRef.current = null;
    };
  }, [scene]);
  useEffect(() => { playerRef.current?.refresh(); }, [working, conversation, brightness]);

  return <canvas ref={canvasRef} aria-hidden="true" data-chat-background={scene}
    className="pointer-events-none absolute inset-0 -z-10 size-full" />;
}
