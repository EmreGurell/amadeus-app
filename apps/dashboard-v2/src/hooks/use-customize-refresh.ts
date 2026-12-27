import { useEffect } from "react";
import { onBackendReady as listenForBackendReady, onGatewayReady as listenForGatewayReady } from "@/lib/api";

type ReadyService = "backend" | "gateway";
export type CustomizeRefreshResult = Partial<Record<ReadyService, boolean>>;
type LoadResult = boolean | CustomizeRefreshResult;

const CHANGED = "amadeus:customize-changed";

/** Something was added or removed: every open list of skills, connections and plugins reads again. */
export function customizeChanged(): void {
  window.dispatchEvent(new Event(CHANGED));
}

export function useCustomizeRefresh(
  load: () => Promise<LoadResult>,
  services: readonly ReadyService[] = ["backend"],
): void {
  const needsBackend = services.includes("backend");
  const needsGateway = services.includes("gateway");

  useEffect(() => {
    let live = true;
    const pending = new Set<ReadyService>();
    if (needsBackend) pending.add("backend");
    if (needsGateway) pending.add("gateway");
    let unlistenBackend: (() => void) | undefined;
    let unlistenGateway: (() => void) | undefined;

    const stopListening = () => {
      unlistenBackend?.();
      unlistenGateway?.();
      unlistenBackend = undefined;
      unlistenGateway = undefined;
    };

    const refresh = async () => {
      try {
        const result = await load();
        if (!live) return;
        if (result === true) {
          pending.clear();
        } else if (result !== false) {
          if (result.backend === true) pending.delete("backend");
          if (result.gateway === true) pending.delete("gateway");
        }
        if (pending.size === 0) stopListening();
      } catch (error) {
        console.warn("Customize verileri yenilenemedi:", error);
      }
    };

    const onBackendReady = () => {
      if (live && pending.has("backend")) void refresh();
    };
    const onGatewayReady = () => {
      if (live && pending.has("gateway")) void refresh();
    };
    const onFocus = () => { void refresh(); };

    const start = async () => {
      const subscriptions = await Promise.all([
        needsBackend ? listenForBackendReady(onBackendReady) : Promise.resolve(undefined),
        needsGateway ? listenForGatewayReady(onGatewayReady) : Promise.resolve(undefined),
      ]);
      [unlistenBackend, unlistenGateway] = subscriptions;
      if (!live || pending.size === 0) {
        stopListening();
        return;
      }
      void refresh();
    };

    window.addEventListener("focus", onFocus);
    window.addEventListener(CHANGED, onFocus);
    void start();
    return () => {
      live = false;
      window.removeEventListener("focus", onFocus);
      window.removeEventListener(CHANGED, onFocus);
      stopListening();
    };
  }, [load, needsBackend, needsGateway]);
}
