import * as SecureStore from 'expo-secure-store';
import type { MacLinkStore } from '../application/connections.ts';
import { parseMacLink } from '../link/mac-link.ts';

const KEY = 'amadeus.mobile.mac-link.v1';
// Holds the key of the encrypted link: stays on this phone, out of backups that move to another one.
const OPTIONS = { keychainAccessible: SecureStore.AFTER_FIRST_UNLOCK_THIS_DEVICE_ONLY };

export function createSecureMacLinkStore(): MacLinkStore {
  return {
    async load() {
      const raw = await SecureStore.getItemAsync(KEY);
      if (!raw) return null;
      try { return parseMacLink(JSON.parse(raw)); } catch { return null; }
    },
    save: (link) => SecureStore.setItemAsync(KEY, JSON.stringify(link), OPTIONS),
    clear: () => SecureStore.deleteItemAsync(KEY),
  };
}
