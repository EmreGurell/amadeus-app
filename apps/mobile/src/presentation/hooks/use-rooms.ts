import { useCallback, useEffect, useState } from 'react';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import type { RoomMessage, RoomSummary } from '../../domain/subagents.ts';
import { container } from '../container.ts';

export type LoadStatus = 'loading' | 'ready' | 'error';
const POLL_MS = 10_000;

function usePolled<T>(load: (signal: AbortSignal) => Promise<T>, initial: T, deps: unknown[]) {
  const [data, setData] = useState<T>(initial);
  const [status, setStatus] = useState<LoadStatus>('loading');
  const [attempt, setAttempt] = useState(0);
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
      } catch {
        if (live) setStatus((current) => current === 'ready' ? 'ready' : 'error');
      }
      if (live) timer = setTimeout(() => void run(), POLL_MS);
    };
    setStatus('loading');
    void run();
    return () => { live = false; clearTimeout(timer); controller.abort(); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [...deps, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { data, status, retry };
}

export function useRooms(config: MobileConnectionConfig) {
  const { data, status, retry } = usePolled<RoomSummary[]>((signal) => container.rooms.list(config, signal), [], [config.baseUrl, config.deviceToken]);
  return { rooms: data, status, retry, source: container.rooms.source };
}

export function useRoomMessages(config: MobileConnectionConfig, roomId: string) {
  const { data, status, retry } = usePolled<RoomMessage[]>((signal) => container.rooms.messages(config, roomId, signal), [], [config.baseUrl, config.deviceToken, roomId]);
  return { messages: data, status, retry, source: container.rooms.source };
}
