import * as Notifications from 'expo-notifications';
import * as SecureStore from 'expo-secure-store';
import { Platform } from 'react-native';
import { createPushRegistrar, type PendingRemoval, type PushEnvironment } from '../application/push-registration.ts';
import { createHttpPushTokenRepository } from '../data/http-push-token-repository.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';

// H7.3b-2: wiring of the push registration to the system. iOS only (Android push is another job).
const DIGEST_KEY = 'amadeus.mobile.push.v1';
const PENDING_KEY = 'amadeus.mobile.push.removal.v1';
const repository = createHttpPushTokenRepository();

// Which APNs server this build's token is for: the aps-environment of the profile the app was signed with. `__DEV__`
// would be wrong (a Release build installed from Xcode is still signed for the sandbox). `expo-application` is only a
// transitive dependency (via expo-notifications), so it is loaded lazily: when it cannot be resolved the sandbox is
// assumed, which is what a direct Xcode install carries, and registration still works instead of crashing the app.
// Not verified for TestFlight / App Store builds. An answer that is neither value (simulator): none, nothing is sent.
async function environment(): Promise<PushEnvironment | null> {
  let value: string | null | undefined;
  try {
    const Application = require('expo-application') as { getIosPushNotificationServiceEnvironmentAsync(): Promise<string | null> };
    value = await Application.getIosPushNotificationServiceEnvironmentAsync();
  } catch {
    return 'sandbox';
  }
  return value === 'development' ? 'sandbox' : value === 'production' ? 'production' : null;
}

const registrar = createPushRegistrar({
  permissionGranted: async () => (await Notifications.getPermissionsAsync()).granted,
  deviceToken: async () => {
    const token = await Notifications.getDevicePushTokenAsync();
    return token.type === 'ios' && typeof token.data === 'string' ? token.data : null;
  },
  environment,
  put: (config, input) => repository.put(config, input),
  remove: (config) => repository.remove(config),
  sentDigest: {
    load: () => SecureStore.getItemAsync(DIGEST_KEY),
    save: async (value) => { if (value === null) await SecureStore.deleteItemAsync(DIGEST_KEY); else await SecureStore.setItemAsync(DIGEST_KEY, value); },
  },
  pendingRemoval: {
    load: async () => {
      try { return JSON.parse((await SecureStore.getItemAsync(PENDING_KEY)) ?? 'null') as PendingRemoval | null; } catch { return null; }
    },
    save: async (value) => { if (value === null) await SecureStore.deleteItemAsync(PENDING_KEY); else await SecureStore.setItemAsync(PENDING_KEY, JSON.stringify(value)); },
  },
});

let bound: MobileConnectionConfig | null = null;

// Registers now (when the permission is already there) and again whenever the system hands the app a new token. Returns
// the stop function.
export function startPushRegistration(config: MobileConnectionConfig): () => void {
  if (Platform.OS !== 'ios') return () => {};
  bound = config;
  void registrar.sync(config);
  const subscription = Notifications.addPushTokenListener((token) => {
    if (typeof token.data === 'string') void registrar.tokenChanged(config, token.data);
  });
  return () => {
    subscription.remove();
    if (bound === config) bound = null;
  };
}

// The person just allowed notifications: the token can be given to the server now.
export function pushPermissionGranted(): void {
  if (Platform.OS === 'ios' && bound) void registrar.sync(bound);
}

// Leaving the pairing: the server forgets this phone's token. Bounded, so a server that is away does not hold the
// person at the settings screen.
export async function unregisterPush(config: MobileConnectionConfig, timeoutMs = 3000): Promise<void> {
  if (Platform.OS !== 'ios') return;
  await Promise.race([registrar.unregister(config), new Promise<void>((resolve) => setTimeout(resolve, timeoutMs))]);
}
