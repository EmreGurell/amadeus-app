import { useCallback, useEffect, useState } from 'react';
import type { MobileConnectionConfig, ProjectSource } from '../../domain/entities.ts';
import { container } from '../container.ts';

const POLL_MS = 4000;

// The sources of one project. While any is still being read (url, file) the list is polled until it settles.
export function useProjectSources(config: MobileConnectionConfig, projectId: number) {
  const [sources, setSources] = useState<ProjectSource[]>([]);
  const [status, setStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [attempt, setAttempt] = useState(0);
  const pending = sources.some((source) => source.status === 'pending');
  useEffect(() => {
    let live = true;
    container.projectSources.list(config, projectId).then(
      (rows) => { if (live) { setSources(rows); setStatus('ready'); } },
      // A failed poll keeps the list that is already on screen.
      () => { if (live) setStatus((current) => (current === 'ready' ? 'ready' : 'error')); },
    );
    return () => { live = false; };
  }, [config.baseUrl, config.deviceToken, projectId, attempt]);
  useEffect(() => {
    if (!pending) return undefined;
    const timer = setTimeout(() => setAttempt((n) => n + 1), POLL_MS);
    return () => clearTimeout(timer);
  }, [pending, attempt]);
  const reload = useCallback(() => setAttempt((n) => n + 1), []);
  return { sources, status, reload };
}
