import { useCallback, useEffect, useRef, useState } from 'react';
import type { LoadStatus } from './use-load.ts';

const POLL_MS = 10_000;

// A read repeated while the page is open. What is shown stays through a failed or repeated read; other deps start anew.
export function usePolled<T>(load: (signal: AbortSignal) => Promise<T>, initial: T, deps: unknown[]) {
  const [data, setData] = useState<T>(initial);
  const [status, setStatus] = useState<LoadStatus>('loading');
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) { first.current = false; return; }
    setData(initial);
    setStatus('loading');
  }, deps); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const controller = new AbortController();
    const run = async (): Promise<void> => {
      try {
        const next = await load(controller.signal);
        if (!live) return;
        setData(next);
        setStatus('ready');
      } catch (failure) {
        if (live) { setError(failure); setStatus((current) => current === 'ready' ? 'ready' : 'error'); }
      }
      if (live) timer = setTimeout(() => void run(), POLL_MS);
    };
    void run();
    return () => { live = false; clearTimeout(timer); controller.abort(); };
  }, [...deps, attempt]); // eslint-disable-line react-hooks/exhaustive-deps
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { data, status, error, retry };
}
