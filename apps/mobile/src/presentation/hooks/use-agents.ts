import { useCallback, useEffect, useState } from 'react';
import type { Agent, MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';

export type AgentsStatus = 'loading' | 'ready' | 'error';

// The agent list, loaded once per pairing. The first agent is the default
// target of a new chat until the pickers arrive.
export function useAgents(config: MobileConnectionConfig) {
  const [agents, setAgents] = useState<Agent[]>([]);
  const [status, setStatus] = useState<AgentsStatus>('loading');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let live = true;
    setStatus('loading');
    container.agents.list(config)
      .then((next) => { if (live) { setAgents(next); setStatus('ready'); } })
      .catch(() => { if (live) setStatus('error'); });
    return () => { live = false; };
  }, [config.baseUrl, config.deviceToken, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { agents, status, retry };
}
