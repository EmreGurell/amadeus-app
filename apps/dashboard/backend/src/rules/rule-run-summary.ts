import { sql, type SQL } from 'drizzle-orm';
import { ruleRuns, tasks } from '../db/schema';
import { TASK_CANCELLED } from '../tasks/task-review-markers';

function cancelledTaskSql(): SQL {
  return sql`(
    ${tasks.status} = 'error'
    AND substr(COALESCE(${tasks.error_message}, ''), 1, ${TASK_CANCELLED.length}) = ${TASK_CANCELLED}
  )`;
}

export function failedRuleRunSql(): SQL {
  const cancelledTask = cancelledTaskSql();
  const deliveryFailed = sql`EXISTS (
      SELECT 1 FROM json_each(
        CASE
          WHEN json_valid(${ruleRuns.detail}) THEN
            CASE
              WHEN json_type(${ruleRuns.detail}, '$.delivery') = 'array'
              THEN json_extract(${ruleRuns.detail}, '$.delivery')
              ELSE '[]'
            END
          ELSE '[]'
        END
      ) AS delivery
      WHERE CASE
        WHEN delivery.type = 'object' THEN json_extract(delivery.value, '$.status')
        ELSE ''
      END IN ('failed', 'blocked_adapter_unavailable')
    )`;
  return sql`(
    ${ruleRuns.outcome} = 'error'
    OR (
      NOT ${cancelledTask}
      AND (${tasks.status} = 'error' OR ${deliveryFailed})
    )
  )`;
}

export function pendingRuleRunSql(): SQL {
  const cancelledTask = cancelledTaskSql();
  return sql`(NOT ${cancelledTask} AND EXISTS (
    SELECT 1 FROM json_each(
      CASE
        WHEN json_valid(${ruleRuns.detail}) THEN
          CASE
            WHEN json_type(${ruleRuns.detail}, '$.delivery') = 'array'
            THEN json_extract(${ruleRuns.detail}, '$.delivery')
            ELSE '[]'
          END
        ELSE '[]'
      END
    ) AS delivery
    WHERE CASE
      WHEN delivery.type = 'object'
        AND json_extract(delivery.value, '$.type') = 'connector'
      THEN json_extract(delivery.value, '$.status')
      ELSE ''
    END = 'pending_result'
  ))`;
}

function unresolvedConnectorDeliverySql(): SQL {
  return sql`EXISTS (
    SELECT 1 FROM json_each(
      CASE
        WHEN json_valid(${ruleRuns.detail}) THEN
          CASE
            WHEN json_type(${ruleRuns.detail}, '$.delivery') = 'array'
            THEN json_extract(${ruleRuns.detail}, '$.delivery')
            ELSE '[]'
          END
        ELSE '[]'
      END
    ) AS delivery
    WHERE delivery.type = 'object'
      AND json_extract(delivery.value, '$.type') = 'connector'
      AND COALESCE(json_extract(delivery.value, '$.status'), '') <> 'sent'
  )`;
}

export function successfulRuleRunSql(): SQL {
  const failed = failedRuleRunSql();
  const unresolved = unresolvedConnectorDeliverySql();
  return sql`(${ruleRuns.outcome} = 'created' AND ${tasks.status} = 'done' AND NOT ${failed} AND NOT ${unresolved})`;
}
