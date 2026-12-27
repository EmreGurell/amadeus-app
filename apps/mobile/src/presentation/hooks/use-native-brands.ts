import { useEffect, useState, useSyncExternalStore } from 'react';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { connectionKey } from '../../application/connection-key.ts';
import { loadNativeBrands, NATIVE_BRANDS_WAIT_MS, nativeBrands, nativeBrandsSettled, subscribeNativeBrands } from '../../application/native-brands.ts';
import { container } from '../container.ts';

// The paired server's native ("api") brands, read once per server; re-renders the caller when the answer replaces the
// built-in fallback list.
export function useNativeBrands(config: MobileConnectionConfig): readonly string[] {
  useEffect(() => { void loadNativeBrands(container.providers, config); }, [config.baseUrl, config.deviceToken]);
  return useSyncExternalStore(subscribeNativeBrands, nativeBrands);
}

// True once the paired server's brand list is in (or its read failed), or after `timeoutMs`; true at once when the
// caller does not need to wait. A stored native agent chat builds its session only then, so the effort it resends is
// decided with the server's list, not the fallback (a brand the fallback does not know would lose its effort).
export function useNativeBrandsSettled(config: MobileConnectionConfig, wait: boolean, timeoutMs = NATIVE_BRANDS_WAIT_MS): boolean {
  const key = connectionKey(config);
  useEffect(() => { void loadNativeBrands(container.providers, config); }, [config.baseUrl, config.deviceToken]);
  const settled = useSyncExternalStore(subscribeNativeBrands, () => nativeBrandsSettled(config));
  const [timedOutFor, setTimedOutFor] = useState<string | null>(null);
  useEffect(() => {
    if (!wait || settled) return undefined;
    const timer = setTimeout(() => setTimedOutFor(key), timeoutMs);
    return () => clearTimeout(timer);
  }, [wait, settled, key, timeoutMs]);
  return !wait || settled || timedOutFor === key;
}
