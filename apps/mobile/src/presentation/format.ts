import type { ConnectionState, Task } from '../domain/entities.ts';
import { colors } from './theme.ts';

export function connectionStateLabel(state: ConnectionState): string {
  return ({
    idle: 'Hazır', connecting: 'Bağlanıyor', online: 'Güncel',
    retrying: 'Yeniden deneniyor', stopped: 'Durduruldu',
  })[state];
}

export function taskStatusLabel(status: string): string {
  const labels: Record<string, string> = {
    pending: 'bekliyor', running: 'çalışıyor', paused: 'duraklatıldı', done: 'tamamlandı', error: 'hata',
  };
  return labels[status] ?? status;
}

export function taskStatusColor(status: string): string {
  const byStatus: Record<string, string> = {
    running: colors.statusRunning, done: colors.statusDone,
    error: colors.statusError, paused: colors.statusPaused,
  };
  return byStatus[status] ?? colors.statusPending;
}

export function resolveAgentLabel(task: Task, agentNames: Map<string, string>): string {
  const id = task.assignedAgentId ?? task.requestedAgentId;
  if (!id) return 'atanmamış';
  return agentNames.get(id) ?? id;
}
