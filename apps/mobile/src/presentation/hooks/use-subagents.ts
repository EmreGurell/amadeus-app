import { useCallback, useEffect, useRef, useState } from 'react';
import { AppState } from 'react-native';
import { subagentNoticeWatch, type SubagentNews } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../../domain/entities.ts';
import type { Subagent } from '../../domain/subagents.ts';
import { NO_BOARD, NO_TASKS, boardOfChat, nextBoard, type ChatBoard } from '../board-tasks-model.ts';
import { container } from '../container.ts';

const POLL_BUSY_MS = 4_000;
const POLL_IDLE_MS = 15_000;

export type SubagentsStatus = 'loading' | 'ready' | 'error';

export const subagentNews = (subagents: readonly Subagent[]): SubagentNews[] =>
  subagents.flatMap(({ agentId, lastNotice }) => lastNotice ? [{ agentId, notice: lastNotice }] : []);

// A chat's sub-agents, polled (faster while one is working). Read-only. `onNews` is given what they handed to the
// person since the list was first read (H7.3e-1).
export function useSubagents(config: MobileConnectionConfig, cliSessionId: string | null, onNews?: (news: SubagentNews[]) => void) {
  const [watch] = useState(subagentNoticeWatch);
  const onNewsRef = useRef(onNews);
  onNewsRef.current = onNews;
  const [subagents, setSubagents] = useState<Subagent[]>([]);
  const [roomId, setRoomId] = useState<string | null>(null);
  const [board, setBoard] = useState<ChatBoard>(NO_BOARD);
  const [status, setStatus] = useState<SubagentsStatus>('loading');
  const [attempt, setAttempt] = useState(0);
  const busyRef = useRef(false);
  useEffect(() => {
    if (!cliSessionId) { setSubagents([]); setRoomId(null); setBoard(NO_BOARD); setStatus('ready'); return; }
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let controller: AbortController | undefined;
    const poll = async (): Promise<void> => {
      controller = new AbortController();
      try {
        const snapshot = await container.subagents.list(config, cliSessionId, controller.signal);
        if (!live) return;
        busyRef.current = snapshot.subagents.some((s) => s.state === 'working');
        setSubagents(snapshot.subagents);
        setRoomId(snapshot.roomId);
        // The same board again keeps the old list; a failed poll leaves the last one (the catch below changes nothing).
        setBoard((before) => nextBoard(before, cliSessionId, snapshot.tasks ?? NO_TASKS));
        setStatus('ready');
        const news = watch.take(snapshot.roomId, subagentNews(snapshot.subagents));
        if (news.length > 0) onNewsRef.current?.(news);
      } catch {
        if (live) setStatus((current) => current === 'ready' ? 'ready' : 'error');
      }
      if (live) timer = setTimeout(() => void poll(), busyRef.current ? POLL_BUSY_MS : POLL_IDLE_MS);
    };
    setStatus('loading');
    watch.restart();
    void poll();
    const subscription = AppState.addEventListener('change', (next) => {
      if (next === 'active' && live) { clearTimeout(timer); void poll(); }
    });
    return () => { live = false; clearTimeout(timer); controller?.abort(); subscription.remove(); };
  }, [config.baseUrl, config.deviceToken, cliSessionId, attempt]);
  const retry = useCallback(() => setAttempt((n) => n + 1), []);
  return { subagents, tasks: boardOfChat(board, cliSessionId), roomId, status, retry };
}
