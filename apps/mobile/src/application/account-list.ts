// The read-only account screen's list, held per paired server (connection-key.ts): another server's accounts are never
// shown, not even while this one's are being read. A refresh of the same server keeps its list on screen until the new
// answer is in; a failed read is an error state with a retry, never an empty list.
import type { AccountSummary, MobileConnectionConfig } from '../domain/entities.ts';
import type { AccountsRepository } from '../domain/repositories.ts';
import { connectionKey } from './connection-key.ts';

export type AccountListState =
  | { status: 'loading' }
  | { status: 'error' }
  | { status: 'ready'; accounts: AccountSummary[]; refreshing: boolean };

const LOADING: AccountListState = { status: 'loading' };

export interface AccountList {
  state(config: MobileConnectionConfig): AccountListState;
  load(config: MobileConnectionConfig): Promise<void>;
  subscribe(listener: () => void): () => void;
}

export function createAccountList(repository: AccountsRepository): AccountList {
  let held: { key: string; state: AccountListState } | null = null;
  // The latest read; an answer to an earlier one (another server, or a refresh overtaken) is dropped.
  let latest = 0;
  const listeners = new Set<() => void>();
  const set = (key: string, state: AccountListState): void => {
    held = { key, state };
    listeners.forEach((listener) => listener());
  };

  return {
    state(config) {
      return held?.key === connectionKey(config) ? held.state : LOADING;
    },
    async load(config) {
      const key = connectionKey(config);
      const read = ++latest;
      const shown = held?.key === key ? held.state : null;
      set(key, shown?.status === 'ready' ? { ...shown, refreshing: true } : LOADING);
      try {
        const accounts = await repository.list(config);
        if (read === latest) set(key, { status: 'ready', accounts, refreshing: false });
      } catch {
        if (read === latest) set(key, { status: 'error' });
      }
    },
    subscribe(listener) {
      listeners.add(listener);
      return () => { listeners.delete(listener); };
    },
  };
}
