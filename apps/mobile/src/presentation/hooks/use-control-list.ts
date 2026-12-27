import { useEffect, useState } from 'react';
import { AppState } from 'react-native';
import type { Agent, MobileConnectionConfig, Task } from '../../domain/entities.ts';
import { container } from '../container.ts';

const POLL_MS = 15_000;

export function useControlList(config: MobileConnectionConfig | null) {
  const [agents, setAgents] = useState<Agent[]>([]);
  const [tasks, setTasks] = useState<Task[]>([]);
  const [error, setError] = useState('');

  async function refresh(): Promise<void> {
    if (!config) return;
    try {
      const list = await container.loadControlList(config);
      setAgents(list.agents);
      setTasks(list.tasks);
      setError('');
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Ajan/görev listesi alınamadı');
    }
  }

  useEffect(() => {
    if (!config) { setAgents([]); setTasks([]); setError(''); return; }
    void refresh();
    const interval = setInterval(() => void refresh(), POLL_MS);
    const subscription = AppState.addEventListener('change', (next) => { if (next === 'active') void refresh(); });
    return () => { clearInterval(interval); subscription.remove(); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config?.baseUrl, config?.deviceToken]);

  return { agents, tasks, error, refresh };
}
