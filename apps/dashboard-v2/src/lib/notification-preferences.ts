// What the desktop app may notify about. Only notifications that exist today are listed here.
export const NOTIFICATION_STORAGE_KEY = "amadeus.v2.notifications";

export interface NotificationPreferences {
  // System notification when a chat or a sub-agent waits for the person while the window is not in front.
  subagentApproval: boolean;
  // System notification when the model leaves the person a notice (NotifyUser) while the window is not in front.
  agentNotice: boolean;
  // Pending-permission count on the Dock icon.
  dockBadge: boolean;
}

export const DEFAULT_NOTIFICATION_PREFERENCES: NotificationPreferences = { subagentApproval: true, agentNotice: true, dockBadge: true };

type Reader = Pick<Storage, "getItem"> | null;
type Writer = Pick<Storage, "setItem"> | null;

function safeStorage(): Storage | null {
  try {
    return typeof window === "undefined" ? null : window.localStorage;
  } catch {
    return null;
  }
}

// Anything that is not a boolean falls back to the default, so a hand-edited value cannot silence a notification by accident.
export function sanitizeNotificationPreferences(raw: unknown): NotificationPreferences {
  const value = typeof raw === "object" && raw !== null && !Array.isArray(raw) ? raw as Record<string, unknown> : {};
  const pick = (key: keyof NotificationPreferences) => typeof value[key] === "boolean" ? value[key] as boolean : DEFAULT_NOTIFICATION_PREFERENCES[key];
  return { subagentApproval: pick("subagentApproval"), agentNotice: pick("agentNotice"), dockBadge: pick("dockBadge") };
}

export function readNotificationPreferences(storage: Reader = safeStorage()): NotificationPreferences {
  try {
    const raw = storage?.getItem(NOTIFICATION_STORAGE_KEY);
    return raw ? sanitizeNotificationPreferences(JSON.parse(raw)) : DEFAULT_NOTIFICATION_PREFERENCES;
  } catch {
    return DEFAULT_NOTIFICATION_PREFERENCES;
  }
}

export function writeNotificationPreferences(preferences: NotificationPreferences, storage: Writer = safeStorage()): boolean {
  try {
    if (!storage) return false;
    storage.setItem(NOTIFICATION_STORAGE_KEY, JSON.stringify(preferences));
    return true;
  } catch {
    return false;
  }
}

// One shared copy for the alert hook, the settings tab and other windows.
let current = readNotificationPreferences();
const listeners = new Set<() => void>();

function publish(next: NotificationPreferences): void {
  current = next;
  listeners.forEach((listener) => listener());
}

function onStorage(event: StorageEvent): void {
  if (event.key === NOTIFICATION_STORAGE_KEY || event.key === null) publish(readNotificationPreferences());
}

export function getNotificationPreferences(): NotificationPreferences {
  return current;
}

export function subscribeNotificationPreferences(listener: () => void): () => void {
  if (listeners.size === 0 && typeof window !== "undefined") window.addEventListener("storage", onStorage);
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0 && typeof window !== "undefined") window.removeEventListener("storage", onStorage);
  };
}

// The change applies for this session even when it cannot be saved; the caller learns whether it persisted.
export function updateNotificationPreferences(patch: Partial<NotificationPreferences>): boolean {
  const next = { ...current, ...patch };
  publish(next);
  return writeNotificationPreferences(next);
}
