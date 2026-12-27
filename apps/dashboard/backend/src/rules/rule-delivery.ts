import type { RoutineDeliveryTarget } from '../db/schema';
import { DISCORD_ACCOUNT_ID } from '../discord/discord-bot';

export type DeliveryAttempt = RoutineDeliveryTarget & {
  status:
    | 'pending_result'
    | 'ready_unposted'
    | 'blocked_adapter_unavailable'
    | 'sent'
    // H7.2d: the run had nothing to report; nothing was written.
    | 'silent'
    | 'failed';
  error?: string;
};

export const CONNECTOR_DELIVERY_SKILL_IDS: readonly string[] = [
  DISCORD_ACCOUNT_ID,
];

function supportsConnectorDelivery(skillId: string): boolean {
  return CONNECTOR_DELIVERY_SKILL_IDS.includes(skillId);
}

export function plannedDelivery(
  targets: RoutineDeliveryTarget[],
): DeliveryAttempt[] {
  return targets.map((target) =>
    target.type === 'agent_chat'
      ? { type: 'agent_chat', status: 'pending_result' as const }
      : target.type === 'origin_chat'
      ? { type: 'origin_chat', chat_session_id: target.chat_session_id, status: 'pending_result' as const }
      : {
          type: 'connector' as const,
          skill_id: target.skill_id,
          destination: target.destination,
          status:
            supportsConnectorDelivery(target.skill_id)
              ? ('pending_result' as const)
              : ('blocked_adapter_unavailable' as const),
        },
  );
}

export function markPreparedDelivery(attempts: DeliveryAttempt[]): DeliveryAttempt[] {
  return attempts.map((attempt) =>
    (attempt.type === 'agent_chat' || attempt.type === 'origin_chat') && attempt.status === 'pending_result'
      ? { ...attempt, status: 'ready_unposted' }
      : attempt,
  );
}
