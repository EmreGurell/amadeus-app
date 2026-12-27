import { useCallback, useEffect, useState } from 'react';
import type { MobileConnectionConfig, Task } from '../../domain/entities.ts';
import { container } from '../container.ts';

export function useTaskDetail(config: MobileConnectionConfig | null, taskId: number) {
  const [task, setTask] = useState<Task | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [reviewBusy, setReviewBusy] = useState(false);
  const [reviewError, setReviewError] = useState('');

  const refresh = useCallback(async (): Promise<void> => {
    if (!config) return;
    try {
      setError('');
      setTask(await container.tasksRepository.get(config, taskId));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Görev alınamadı');
    } finally {
      setLoading(false);
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [config?.baseUrl, config?.deviceToken, taskId]);

  useEffect(() => { void refresh(); }, [refresh]);

  async function review(accepted: boolean, evidence: string): Promise<boolean> {
    if (!config || !task || reviewBusy) return false;
    setReviewBusy(true);
    setReviewError('');
    try {
      const updated = await container.tasksRepository.review(config, task.id, {
        accepted, evidence, expectedUpdatedAt: task.updatedAt,
      });
      setTask(updated);
      return true;
    } catch (err) {
      setReviewError(err instanceof Error ? err.message : 'İnceleme kaydedilemedi');
      return false;
    } finally {
      setReviewBusy(false);
    }
  }

  return { task, loading, error, refresh, review, reviewBusy, reviewError };
}
