import { useCallback, useEffect, useState } from 'react';
import type { Agent, ChatProjectSummary, ChatSessionSummary, MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';

export type SidebarStatus = 'loading' | 'ready' | 'error';

// The drawer's chat and project lists. Loaded once the device is paired and
// again each time the drawer opens (no polling: the drawer is mostly closed).
// Agents load beside them, not with them: avatars are secondary, so a slow or
// hanging /agents never holds the lists back, and a failed agent load keeps the
// last list (rows fall back to provider logos) instead of failing the drawer.
export function useSidebarData(config: MobileConnectionConfig | null) {
  const [sessions, setSessions] = useState<ChatSessionSummary[]>([]);
  const [projects, setProjects] = useState<ChatProjectSummary[]>([]);
  const [agents, setAgents] = useState<Agent[]>([]);
  const [status, setStatus] = useState<SidebarStatus>('loading');

  const refresh = useCallback(async (): Promise<void> => {
    if (!config) return;
    void container.agents.list(config).then(setAgents, () => {});
    try {
      const [nextSessions, nextProjects] = await Promise.all([
        container.chatLibrary.sessions(config), container.chatLibrary.projects(config),
      ]);
      setSessions(nextSessions);
      setProjects(nextProjects);
      setStatus('ready');
    } catch {
      setStatus('error');
    }
  }, [config?.baseUrl, config?.deviceToken]);

  useEffect(() => {
    if (!config) { setSessions([]); setProjects([]); setAgents([]); setStatus('loading'); return; }
    void refresh();
  }, [refresh]);

  return { sessions, projects, agents, status, refresh };
}
