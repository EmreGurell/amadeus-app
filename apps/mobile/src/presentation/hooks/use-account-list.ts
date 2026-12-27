import { useCallback, useEffect, useMemo, useSyncExternalStore } from 'react';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import { createAccountList, type AccountListState } from '../../application/account-list.ts';
import { container } from '../container.ts';

// The paired server's accounts for the read-only account screen: read when the screen opens and when the server
// changes, again on refresh. Another server's list is never returned (account-list.ts).
export function useAccountList(config: MobileConnectionConfig): { state: AccountListState; refresh: () => void } {
  const list = useMemo(() => createAccountList(container.accounts), []);
  useEffect(() => { void list.load(config); }, [list, config.baseUrl, config.deviceToken]);
  const state = useSyncExternalStore(list.subscribe, () => list.state(config));
  const refresh = useCallback(() => { void list.load(config); }, [list, config]);
  return { state, refresh };
}
