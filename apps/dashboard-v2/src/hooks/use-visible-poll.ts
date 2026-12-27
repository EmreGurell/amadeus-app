import { useCallback, useEffect, useRef, useState } from "react";

// One cancellable request at a time. Hidden windows have neither a timer nor an active read.
export function useVisiblePoll<T>(load: (signal: AbortSignal) => Promise<T>, intervalMs: number, enabled = true) {
  const [data, setData] = useState<T | null>(null);
  const [failed, setFailed] = useState(false);
  const pollNow = useRef<() => void>(() => {});
  useEffect(() => {
    if (!enabled) return;
    let active = true;
    let controller: AbortController | null = null;
    let timer: ReturnType<typeof setInterval> | undefined;
    const poll = () => {
      if (!active || document.visibilityState !== "visible" || controller) return;
      const request = new AbortController(); controller = request;
      void load(request.signal).then((value) => {
        if (active && !request.signal.aborted) { setData(value); setFailed(false); }
      }).catch(() => {
        if (active && !request.signal.aborted) setFailed(true);
      }).finally(() => { if (controller === request) controller = null; });
    };
    const pause = () => {
      clearInterval(timer); timer = undefined;
      controller?.abort(); controller = null;
    };
    const visibilityChanged = () => {
      pause();
      if (document.visibilityState === "visible") {
        poll(); timer = setInterval(poll, intervalMs);
      }
    };
    pollNow.current = poll;
    visibilityChanged();
    document.addEventListener("visibilitychange", visibilityChanged);
    return () => {
      active = false; pause(); pollNow.current = () => {};
      document.removeEventListener("visibilitychange", visibilityChanged);
    };
  }, [load, intervalMs, enabled]);
  return { data, failed, refresh: useCallback(() => pollNow.current(), []) };
}
