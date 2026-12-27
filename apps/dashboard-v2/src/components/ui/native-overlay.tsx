import { createElement, useLayoutEffect, useState, type ComponentType, type ComponentProps } from "react";
import { acquireOverlay } from "@/lib/native-overlay";
import { useSessionVisible } from "./session-visibility";

type OpenProps = { open?: boolean; defaultOpen?: boolean; onOpenChange?: (open: boolean) => void };
// Open only after native children have acknowledged hide; keep the lock through
// Radix's 100ms exit animation. Nested overlays own independent locks.
export function withNativeOverlay<T extends OpenProps>(Primitive: ComponentType<T>) {
  return function NativeOverlay(props: ComponentProps<typeof Primitive>) {
    const [local, setLocal] = useState(props.defaultOpen ?? false);
    const [ready, setReady] = useState(false);
    const visible = useSessionVisible();
    const wanted = (props.open ?? local) && visible;
    useLayoutEffect(() => {
      if (!wanted) { setReady(false); return; }
      const lock = acquireOverlay();
      let cancelled = false;
      if (!lock.pending) setReady(true);
      else void lock.ready.then(() => { if (!cancelled) setReady(true); }).catch(() => {});
      return () => { cancelled = true; setTimeout(lock.release, 150); };
    }, [wanted]);
    return createElement(Primitive, { ...props, defaultOpen: undefined, open: wanted && ready,
      onOpenChange(open: boolean) { setLocal(open); props.onOpenChange?.(open); },
    } as T);
  };
}

// For custom overlays (including toast bodies) that do not have a Radix Root.
export function NativeOverlayContent({ children }: { children: React.ReactNode }) {
  const [ready, setReady] = useState(false);
  useLayoutEffect(() => {
    const lock = acquireOverlay(); let cancelled = false;
    if (!lock.pending) setReady(true);
    else void lock.ready.then(() => { if (!cancelled) setReady(true); }).catch(() => {});
    return () => { cancelled = true; setTimeout(lock.release, 150); };
  }, []);
  return ready ? children : null;
}
