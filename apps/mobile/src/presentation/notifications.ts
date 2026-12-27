import * as Notifications from 'expo-notifications';
import { useEffect, useRef } from 'react';
import { AppState, Platform } from 'react-native';
import { chatHrefFromData } from '../application/notification-payload.ts';
import type { LocalNotification } from '../application/notification-policy.ts';
import { pushPermissionGranted } from './push.ts';

const CHANNEL_ID = 'chat';
let configured = false;

// Call once at startup. A notification is never shown over the screen the person is already looking at.
export function configureNotifications(): void {
  if (configured) return;
  configured = true;
  Notifications.setNotificationHandler({
    handleNotification: async () => ({ shouldShowBanner: false, shouldShowList: false, shouldPlaySound: false, shouldSetBadge: false }),
  });
  if (Platform.OS === 'android') {
    void Notifications.setNotificationChannelAsync(CHANNEL_ID, { name: 'Sohbet', importance: Notifications.AndroidImportance.HIGH });
  }
}

let permission: Promise<boolean> | null = null;

// Asked when the person sends a message (they are looking at the app and know why), not when a notification is
// already due. A "no" is remembered for this run; the system does not ask twice anyway.
export function ensureNotificationPermission(): Promise<boolean> {
  permission ??= (async () => {
    const current = await Notifications.getPermissionsAsync();
    if (current.granted) return true;
    if (!current.canAskAgain) return false;
    const granted = (await Notifications.requestPermissionsAsync()).granted;
    // A server push needs the phone's token, which only exists once the person has said yes.
    if (granted) pushPermissionGranted();
    return granted;
  })().catch(() => false);
  return permission;
}

// Fires only while the app is not in front. These are local notifications driven by the running stream, so they
// reach the phone only while the system keeps the app alive in the background; an event that arrives after the
// system suspended it needs a server push, which is separate work. `href` is the chat to open when the notification is tapped, when known.
export async function notifyInBackground(notification: LocalNotification, href?: string): Promise<void> {
  if (AppState.currentState === 'active') return;
  if (!(await ensureNotificationPermission())) return;
  await Notifications.scheduleNotificationAsync({
    content: { ...notification, ...(href ? { data: { href } } : {}) },
    trigger: Platform.OS === 'android' ? { channelId: CHANNEL_ID } : null,
  });
}

// Tapping a notification (a local one or a server push) opens its chat. The hook also delivers the tap that launched the app from closed, which a
// plain listener registered after startup would miss; each tap is handled once.
export function useNotificationOpen(open: (href: string) => void): void {
  const response = Notifications.useLastNotificationResponse();
  const handled = useRef<string | null>(null);
  useEffect(() => {
    if (!response) return;
    const id = `${response.notification.request.identifier}:${response.notification.date}`;
    if (handled.current === id) return;
    handled.current = id;
    // A server push's data is not trusted: only a chat of this app opens.
    const href = chatHrefFromData(response.notification.request.content.data);
    if (href) open(href);
  }, [response, open]);
}
