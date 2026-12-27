import { useCallback, useEffect, useMemo, useState } from 'react';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import type { SubagentEvent } from '../../domain/subagents.ts';
import { container } from '../container.ts';
import { eventsToLines } from '../subagent-model.ts';

const PAGE = 200;
const MAX_PAGES = 10;
const POLL_MS = 3_000;

export type SubagentEventsStatus = 'loading' | 'ready' | 'error';

// One sub-agent's journal, loaded in pages and (while it works) topped up every few seconds. Read-only. `noticeId`: the
// last thing it handed to the person, as the polled list tells it (H7.3e-1).
export function useSubagentEvents(config: MobileConnectionConfig, sessionId: string, working: boolean, noticeId?: string) {
  const [events, setEvents] = useState<SubagentEvent[]>([]);
  const [status, setStatus] = useState<SubagentEventsStatus>('loading');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const controller = new AbortController();
    let lastSeq = 0;
    const bySeq = new Map<number, SubagentEvent>();
    const fetchAll = async (): Promise<void> => {
      for (let page = 0; page < MAX_PAGES; page += 1) {
        const batch = await container.subagents.events(config, sessionId, lastSeq, PAGE, controller.signal);
        for (const event of batch) { bySeq.set(event.seq, event); lastSeq = Math.max(lastSeq, event.seq); }
        if (batch.length < PAGE) break;
      }
    };
    const tick = async (): Promise<void> => {
      try {
        await fetchAll();
        if (!live) return;
        setEvents([...bySeq.values()]);
        setStatus('ready');
      } catch {
        if (live) setStatus((current) => current === 'ready' ? 'ready' : 'error');
      }
      if (live && working) timer = setTimeout(() => void tick(), POLL_MS);
    };
    setStatus('loading');
    void tick();
    return () => { live = false; clearTimeout(timer); controller.abort(); };
  }, [config.baseUrl, config.deviceToken, sessionId, working, attempt]);
  const lines = useMemo(() => eventsToLines(events), [events]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  // The journal of an agent that is done is not polled: a short turn between two list reads would leave it out. Only
  // another notice starts this read, never the journal's own state.
  useEffect(() => {
    if (noticeId && status === 'ready' && !events.some((event) => event.itemId === noticeId)) retry();
  }, [noticeId]);
  return { lines, status, retry };
}
