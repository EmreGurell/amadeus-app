// The app's own updates (src-tauri/src/updates.rs): one state for the settings
// page and the sidebar's update button.
import { Channel, invoke } from "@tauri-apps/api/core";
import { tServer } from "@amadeus/chat-core/i18n";
import { language } from "@/lib/i18n";

export type ReleaseChannel = "stable" | "beta";
export interface AppUpdateStatus { version: string; supported: boolean; channel: ReleaseChannel }
export interface AppUpdate { version: string; notes: string | null }

export type AppUpdatePhase =
  | { kind: "idle" }
  | { kind: "checking" }
  | { kind: "current" }
  | { kind: "available"; update: AppUpdate }
  /** `percent` is null while the size is unknown, 100 while it is being installed. */
  | { kind: "installing"; update: AppUpdate; percent: number | null }
  | { kind: "failed"; message: string; update?: AppUpdate };

export interface AppUpdateState { status: AppUpdateStatus | null; phase: AppUpdatePhase }

export const APP_UPDATE_POLL_MS = 6 * 60 * 60_000;

const errorMessage = (error: unknown) => tServer(error instanceof Error ? error.message : String(error));

let state: AppUpdateState = { status: null, phase: { kind: "idle" } };
const listeners = new Set<() => void>();
// A check that was overtaken by a channel change must not show its answer.
let generation = 0;

function set(next: Partial<AppUpdateState>) {
  state = { ...state, ...next };
  for (const listener of listeners) listener();
}

export const readAppUpdate = () => state;
export function subscribeAppUpdate(listener: () => void): () => void {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export async function loadAppUpdateStatus(): Promise<AppUpdateStatus | null> {
  if (!("__TAURI_INTERNALS__" in window)) return null;
  if (state.status) return state.status;
  const status = await invoke<AppUpdateStatus>("update_status").catch(() => null);
  if (status) set({ status });
  return status;
}

/** `quiet`: the look the app takes by itself; a failure of it is not shown. */
export async function checkAppUpdate({ quiet = false } = {}): Promise<void> {
  const status = await loadAppUpdateStatus();
  if (!status?.supported || state.phase.kind === "checking" || state.phase.kind === "installing") return;
  const mine = ++generation;
  const before = state.phase;
  if (!quiet) set({ phase: { kind: "checking" } });
  try {
    const update = await invoke<AppUpdate | null>("update_check");
    if (mine === generation) set({ phase: update ? { kind: "available", update } : { kind: "current" } });
  } catch (error) {
    if (mine === generation) set({ phase: quiet ? before : { kind: "failed", message: errorMessage(error) } });
  }
}

export async function setAppUpdateChannel(channel: ReleaseChannel): Promise<void> {
  if (state.phase.kind === "installing") return;
  generation += 1;
  try {
    const status = await invoke<AppUpdateStatus>("update_set_channel", { channel });
    set({ status, phase: { kind: "idle" } });
  } catch (error) {
    set({ phase: { kind: "failed", message: errorMessage(error) } });
    return;
  }
  await checkAppUpdate();
}

/** Ends with the app closing and the new version opening. */
export async function installAppUpdate(): Promise<void> {
  const update = state.phase.kind === "available" || state.phase.kind === "failed" ? state.phase.update : undefined;
  if (!update) return;
  generation += 1;
  const mine = generation;
  set({ phase: { kind: "installing", update, percent: null } });
  const onProgress = new Channel<{ received: number; total: number | null }>();
  onProgress.onmessage = ({ received, total }) => {
    if (mine !== generation || state.phase.kind !== "installing" || !total) return;
    const percent = Math.min(100, Math.floor((received / total) * 100));
    if (percent !== state.phase.percent) set({ phase: { kind: "installing", update, percent } });
  };
  try {
    await invoke("update_install", { version: update.version, language: language(), onProgress });
  } catch (error) {
    set({ phase: { kind: "failed", message: errorMessage(error), update } });
  }
}

export function resetAppUpdateForTests() {
  generation += 1;
  set({ status: null, phase: { kind: "idle" } });
}
