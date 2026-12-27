import * as SecureStore from 'expo-secure-store';
import { assertSecureServerUrl } from '../domain/validation.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ConnectionConfigStore, ReplayCursorStore } from '../domain/repositories.ts';

const CONFIG_KEY = 'amadeus.mobile.connection.v1';
const CURSOR_PREFIX = 'amadeus.mobile.cursor.v1.';

function validate(config: MobileConnectionConfig): MobileConnectionConfig {
  const baseUrl = assertSecureServerUrl(config.baseUrl);
  const deviceToken = config.deviceToken.trim();
  const sessionId = config.sessionId.trim();
  if (!deviceToken.startsWith('amd_')) throw new Error('Geçerli bir cihaz anahtarı gir');
  if (!sessionId) throw new Error('Oturum kimliği gerekli');
  return { baseUrl, deviceToken, sessionId };
}

// Backs both ports (ConnectionConfigStore, ReplayCursorStore) with one
// Keychain-backed implementation - they share the same storage engine and
// splitting them into two files/classes would buy no real isolation.
export function createSecureConnectionStore(): ConnectionConfigStore & ReplayCursorStore {
  return {
    async load(): Promise<MobileConnectionConfig | null> {
      const raw = await SecureStore.getItemAsync(CONFIG_KEY);
      if (!raw) return null;
      try {
        return validate(JSON.parse(raw) as MobileConnectionConfig);
      } catch {
        await SecureStore.deleteItemAsync(CONFIG_KEY);
        return null;
      }
    },
    async save(config: MobileConnectionConfig): Promise<MobileConnectionConfig> {
      const validated = validate(config);
      await SecureStore.setItemAsync(CONFIG_KEY, JSON.stringify(validated));
      return validated;
    },
    async clear(): Promise<void> {
      await SecureStore.deleteItemAsync(CONFIG_KEY);
    },
    async loadCursor(sessionId: string): Promise<number> {
      const raw = await SecureStore.getItemAsync(CURSOR_PREFIX + sessionId);
      const value = Number(raw ?? '0');
      return Number.isSafeInteger(value) && value >= 0 ? value : 0;
    },
    async saveCursor(sessionId: string, cursor: number): Promise<void> {
      if (!Number.isSafeInteger(cursor) || cursor < 0) throw new Error('Geçersiz olay imleci');
      await SecureStore.setItemAsync(CURSOR_PREFIX + sessionId, String(cursor));
    },
  };
}
