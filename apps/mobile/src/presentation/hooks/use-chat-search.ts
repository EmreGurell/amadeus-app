import { useEffect, useState } from 'react';
import type { ChatSearchHit } from '../../domain/entities.ts';

const DEBOUNCE_MS = 300;

export type ChatSearchState = { status: 'idle' | 'loading' | 'error'; hits: ChatSearchHit[] } | { status: 'ready'; hits: ChatSearchHit[] };

// Server-side search of titles and message text for the drawer's box. It waits for a pause in typing and drops
// the answer of a query that was superseded.
export function useChatSearch(search: (query: string, signal: AbortSignal) => Promise<ChatSearchHit[]>, query: string): ChatSearchState {
  const [state, setState] = useState<ChatSearchState>({ status: 'idle', hits: [] });
  const text = query.trim();
  useEffect(() => {
    if (text === '') { setState({ status: 'idle', hits: [] }); return undefined; }
    // Hits of the previous query stay on screen until the new ones arrive.
    setState((current) => ({ status: 'loading', hits: current.hits }));
    const abort = new AbortController();
    const timer = setTimeout(() => {
      search(text, abort.signal).then(
        (hits) => { if (!abort.signal.aborted) setState({ status: 'ready', hits }); },
        () => { if (!abort.signal.aborted) setState({ status: 'error', hits: [] }); },
      );
    }, DEBOUNCE_MS);
    return () => { clearTimeout(timer); abort.abort(); };
  }, [text, search]);
  return state;
}
