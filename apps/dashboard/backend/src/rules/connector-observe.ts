export const OBSERVE_TOOL_KEY = 'observe_tool';

export function observeToolName(connection: unknown): string | null {
  if (!connection || typeof connection !== 'object' || Array.isArray(connection)) {
    return null;
  }
  const tool = (connection as Record<string, unknown>)[OBSERVE_TOOL_KEY];
  if (typeof tool !== 'string') return null;
  const trimmed = tool.trim();
  return trimmed.length > 0 ? trimmed : null;
}

export function unreadPayloadFromObserve(body: {
  is_error?: boolean;
  text?: string;
  structured?: unknown;
}): unknown | null {
  if (body.is_error) return null;
  if (body.structured !== undefined && body.structured !== null) {
    return body.structured;
  }
  if (typeof body.text !== 'string' || body.text.trim().length === 0) {
    return null;
  }
  try {
    return JSON.parse(body.text) as unknown;
  } catch {
    return null;
  }
}
