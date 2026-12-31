import { listen } from "@tauri-apps/api/event";
import { notificationAccess, takeNotificationChat } from "@/lib/desktop-bridge";
import { getNotificationPreferences } from "@/lib/notification-preferences";

const OPEN_EVENT = "notification-open-chat";

// macOS puts its question once; asked while the person is here, not when the first notification has to come through.
export function askForNotifications(): void {
  const { subagentApproval, agentNotice } = getNotificationPreferences();
  if (subagentApproval || agentNotice) void notificationAccess(true).catch(() => console.warn("Bildirim izni sorulamadı."));
}

export function onNotificationOpensChat(open: (sessionId: number) => void): () => void {
  if (!("__TAURI_INTERNALS__" in window)) return () => undefined;
  let stopped = false;
  let stop: (() => void) | undefined;
  // The event only says that there is one: a click can also have started the app, before anything listened.
  const take = () => { void takeNotificationChat().then((chat) => { if (chat !== null) open(chat); }).catch(() => undefined); };
  void listen(OPEN_EVENT, take)
    .then((unlisten) => { if (stopped) return unlisten(); stop = unlisten; take(); }, () => console.warn("Bildirim tıklamaları dinlenemiyor."));
  return () => { stopped = true; stop?.(); };
}
