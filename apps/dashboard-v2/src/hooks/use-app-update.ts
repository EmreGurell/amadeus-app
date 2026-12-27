import { useEffect, useSyncExternalStore } from "react";
import { APP_UPDATE_POLL_MS, checkAppUpdate, loadAppUpdateStatus, readAppUpdate, subscribeAppUpdate } from "@/lib/app-updates";

/** `watch`: this place also looks for a new version, at the start and every few hours. */
export function useAppUpdate({ watch = false } = {}) {
  const state = useSyncExternalStore(subscribeAppUpdate, readAppUpdate, readAppUpdate);
  useEffect(() => {
    if (!watch) { void loadAppUpdateStatus(); return; }
    void checkAppUpdate({ quiet: true });
    const timer = window.setInterval(() => void checkAppUpdate({ quiet: true }), APP_UPDATE_POLL_MS);
    return () => window.clearInterval(timer);
  }, [watch]);
  return state;
}
