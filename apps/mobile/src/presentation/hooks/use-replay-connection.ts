import { useEffect, useMemo, useState } from 'react';
import { AppState } from 'react-native';
import type { ConnectionState, HarnessEvent, MobileConnectionConfig } from '../../domain/entities.ts';
import { ReplaySession } from '../../application/replay-session.ts';
import { container } from '../container.ts';
import { connectionStateLabel } from '../format.ts';

export function useReplayConnection(config: MobileConnectionConfig | null) {
  const [events, setEvents] = useState<HarnessEvent[]>([]);
  const [state, setState] = useState<ConnectionState>('idle');
  const [detail, setDetail] = useState('Cihazını eşleştir');

  const session = useMemo(() => new ReplaySession({
    events: container.harnessEvents,
    cursors: container.connectionStore,
    onEvents: (incoming) => setEvents((current) => mergeEvents(current, incoming)),
    onState: (next, message) => { setState(next); setDetail(message ?? connectionStateLabel(next)); },
  }), []);

  useEffect(() => {
    if (!config) { setEvents([]); setState('idle'); setDetail('Cihazını eşleştir'); return; }
    setEvents([]);
    void session.connect(config);
    const subscription = AppState.addEventListener('change', (next) => {
      if (next === 'active') session.foreground();
    });
    return () => { subscription.remove(); session.stop(false); };
  }, [config?.baseUrl, config?.deviceToken, config?.sessionId, session]);

  return { events, state, detail };
}

function mergeEvents(current: HarnessEvent[], incoming: HarnessEvent[]): HarnessEvent[] {
  const bySeq = new Map(current.map((event) => [event.seq, event]));
  for (const event of incoming) bySeq.set(event.seq, event);
  return [...bySeq.values()].sort((a, b) => a.seq - b.seq);
}
