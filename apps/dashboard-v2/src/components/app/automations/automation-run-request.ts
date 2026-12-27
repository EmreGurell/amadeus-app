export async function sendAutomationRunRequest<T>(
  ruleId: number,
  send: (path: string, idempotencyKey: string) => Promise<T>,
): Promise<T> {
  const idempotencyKey = crypto.randomUUID();
  return send(`/rules/${ruleId}/run`, idempotencyKey);
}
