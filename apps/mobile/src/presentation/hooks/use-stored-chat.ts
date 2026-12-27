import { useCallback, useEffect, useState } from 'react';
import type { TranscriptItem } from '@amadeus/chat-core';
import type { ChatSessionRecord, MobileConnectionConfig } from '../../domain/entities.ts';
import { container } from '../container.ts';

export type StoredChatStatus = 'loading' | 'ready' | 'error' | 'missing';

// A stored chat: its row (target and CLI identity) and its transcript, loaded together.
export function useStoredChat(config: MobileConnectionConfig, sessionId: number) {
  const [record, setRecord] = useState<ChatSessionRecord | null>(null);
  const [workdir, setWorkdir] = useState<string | null>(null);
  const [items, setItems] = useState<TranscriptItem[]>([]);
  const [status, setStatus] = useState<StoredChatStatus>('loading');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    const abort = new AbortController();
    setStatus('loading');
    Promise.all([container.chatLibrary.sessions(config), container.loadChatHistory(config, sessionId, abort.signal)])
      .then(async ([rows, history]) => {
        const row = rows.find((candidate) => candidate.id === sessionId) ?? null;
        // A repository chat resumes in its checkout folder; without it the CLI would run in the wrong place.
        const path = row && row.projectId !== null && !row.adhocWorkdir
          ? await container.chatLibrary.repoPath(config, row.projectId) : null;
        if (abort.signal.aborted) return;
        setRecord(row);
        setWorkdir(path);
        setItems(history);
        setStatus(row ? 'ready' : 'missing');
      })
      .catch(() => { if (!abort.signal.aborted) setStatus('error'); });
    return () => abort.abort();
  }, [config.baseUrl, config.deviceToken, sessionId, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { record, workdir, items, status, retry };
}
