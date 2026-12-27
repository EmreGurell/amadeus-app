import { SHORTCUT_STORAGE_KEY, readShortcutOverrides, writeShortcutOverrides, type ShortcutOverrides } from "@/lib/shortcuts";

// One shared copy of the user's overrides for every window listener and the settings screen.
let overrides: ShortcutOverrides = readShortcutOverrides();
const listeners = new Set<() => void>();

function publish(next: ShortcutOverrides): void {
  overrides = next;
  listeners.forEach((listener) => listener());
}

function onStorage(event: StorageEvent): void {
  if (event.key === SHORTCUT_STORAGE_KEY || event.key === null) publish(readShortcutOverrides());
}

export function getShortcutOverrides(): ShortcutOverrides {
  return overrides;
}

export function subscribeShortcutOverrides(listener: () => void): () => void {
  if (listeners.size === 0 && typeof window !== "undefined") window.addEventListener("storage", onStorage);
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && typeof window !== "undefined") window.removeEventListener("storage", onStorage);
  };
}

// The change applies for this session even when it cannot be saved; the caller learns whether it persisted.
export function updateShortcutOverrides(next: ShortcutOverrides): boolean {
  publish(next);
  return writeShortcutOverrides(next);
}

// While the settings screen is capturing a new binding, app shortcuts must not fire on the keys being pressed.
let recording = false;
export function setShortcutRecording(active: boolean): void {
  recording = active;
}
export function isShortcutRecording(): boolean {
  return recording;
}
