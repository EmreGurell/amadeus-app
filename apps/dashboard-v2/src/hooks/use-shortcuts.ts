import { useEffect, useRef, useSyncExternalStore } from "react";
import { getShortcutOverrides, isShortcutRecording, subscribeShortcutOverrides } from "@/lib/shortcut-store";
import { focusContextOf, resolveShortcut, type ShortcutId, type ShortcutOverrides } from "@/lib/shortcuts";

export function useShortcutOverrides(): ShortcutOverrides {
  return useSyncExternalStore(subscribeShortcutOverrides, getShortcutOverrides, getShortcutOverrides);
}

export type ShortcutHandlers = Partial<Record<ShortcutId, () => void>>;

// Capture phase so the terminal's own key handling does not swallow a shortcut meant for the app.
// A shortcut without a handler here is left alone for whoever else wants the key.
export function useShortcutHandlers(handlers: ShortcutHandlers): void {
  const handlersRef = useRef(handlers);
  handlersRef.current = handlers;
  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.isComposing || isShortcutRecording()) return;
      const id = resolveShortcut(event, getShortcutOverrides(), focusContextOf(event.target));
      const handler = id === null ? undefined : handlersRef.current[id];
      if (!handler) return;
      event.preventDefault();
      event.stopPropagation();
      handler();
    };
    window.addEventListener("keydown", onKeyDown, true);
    return () => window.removeEventListener("keydown", onKeyDown, true);
  }, []);
}
