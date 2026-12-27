import { useEffect, useState } from 'react';
import type { VaultSearchResult } from '../../domain/entities.ts';

const DEBOUNCE_MS = 300;

// The drawer's Vault section: only there when the server answers. "unavailable" (no route, not ready, a failed
// request) simply shows nothing; the chat results above are unaffected.
export type VaultSearchState = { status: 'idle' | 'loading' | 'unavailable' } | { status: 'ready'; result: VaultSearchResult };

export function useVaultSearch(search: (query: string, signal: AbortSignal) => Promise<VaultSearchResult | null>, query: string): VaultSearchState {
  const [state, setState] = useState<VaultSearchState>({ status: 'idle' });
  const text = query.trim();
  useEffect(() => {
    if (text === '') { setState({ status: 'idle' }); return undefined; }
    setState((current) => (current.status === 'ready' ? current : { status: 'loading' }));
    const abort = new AbortController();
    const timer = setTimeout(() => {
      search(text, abort.signal).then(
        (result) => { if (!abort.signal.aborted) setState(result ? { status: 'ready', result } : { status: 'unavailable' }); },
        () => { if (!abort.signal.aborted) setState({ status: 'unavailable' }); },
      );
    }, DEBOUNCE_MS);
    return () => { clearTimeout(timer); abort.abort(); };
  }, [text, search]);
  return state;
}
