import { useSyncExternalStore } from "react";
import { getNotificationPreferences, subscribeNotificationPreferences, type NotificationPreferences } from "@/lib/notification-preferences";

export function useNotificationPreferences(): NotificationPreferences {
  return useSyncExternalStore(subscribeNotificationPreferences, getNotificationPreferences, getNotificationPreferences);
}
