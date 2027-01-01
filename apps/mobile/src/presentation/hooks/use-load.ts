import { useCallback, useEffect, useState } from 'react';

export type LoadStatus = 'loading' | 'ready' | 'error';
export type Loaded<T> = { status: 'loading' } | { status: 'ready'; data: T } | { status: 'error'; error: unknown };

// One read, again when deps change or on retry. An answer to an older question is dropped; a retry keeps what is shown
// until the new answer is there.
export function useLoad<T>(load: (signal: AbortSignal) => Promise<T>, deps: unknown[], delayMs = 0): { state: Loaded<T>; retry: () => void } {
  const [state, setState] = useState<Loaded<T>>({ status: 'loading' });
  const [attempt, setAttempt] = useState(0);
  useEffect(() => { setState({ status: 'loading' }); }, deps); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    const abort = new AbortController();
    const timer = setTimeout(() => {
      load(abort.signal).then(
        (data) => { if (!abort.signal.aborted) setState({ status: 'ready', data }); },
        (error: unknown) => { if (!abort.signal.aborted) setState({ status: 'error', error }); },
      );
    }, delayMs);
    return () => { clearTimeout(timer); abort.abort(); };
  }, [...deps, attempt]); // eslint-disable-line react-hooks/exhaustive-deps
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { state, retry };
}
