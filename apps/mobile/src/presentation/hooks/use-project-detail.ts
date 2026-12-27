import { useFocusEffect } from 'expo-router';
import { useCallback, useEffect, useRef, useState } from 'react';
import type { ChatProject, MobileConnectionConfig, ProjectSession } from '../../domain/entities.ts';
import { container } from '../container.ts';

export type ProjectDetailStatus = 'loading' | 'ready' | 'error' | 'missing';

// A chat project with the chats inside it. The backend has no single-project
// read for the phone's needs beyond the list, so the project is picked from it.
export function useProjectDetail(config: MobileConnectionConfig, projectId: number) {
  const [project, setProject] = useState<ChatProject | null>(null);
  const [sessions, setSessions] = useState<ProjectSession[]>([]);
  const [status, setStatus] = useState<ProjectDetailStatus>('loading');
  const [attempt, setAttempt] = useState(0);
  // Bumped by every edit; a load that started before one must not overwrite the saved project with older data.
  const edits = useRef(0);
  useEffect(() => {
    let live = true;
    const startedAt = edits.current;
    // Reloads (retry, coming back to the screen) keep showing what is already there instead of a blank.
    setStatus((current) => (current === 'ready' ? 'ready' : 'loading'));
    Promise.all([container.chatProjects.list(config), container.chatProjects.sessions(config, projectId)])
      .then(([projects, rows]) => {
        if (!live) return;
        const found = projects.find((candidate) => candidate.id === projectId) ?? null;
        if (edits.current === startedAt) setProject(found);
        setSessions(rows);
        setStatus(found || edits.current !== startedAt ? 'ready' : 'missing');
      })
      .catch((error: unknown) => {
        if (!live) return;
        // The sessions route answers 404 for a project deleted elsewhere.
        setStatus((error as { status?: unknown } | null)?.status === 404 ? 'missing' : 'error');
      });
    return () => { live = false; };
  }, [config.baseUrl, config.deviceToken, projectId, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  // The stack keeps this screen mounted behind a chat; coming back, its chats may have new messages.
  useFocusEffect(useCallback(() => { setAttempt((n) => n + 1); }, []));
  const applyProject = useCallback((next: ChatProject) => { edits.current += 1; setProject(next); }, []);
  return { project, sessions, status, retry, applyProject };
}
