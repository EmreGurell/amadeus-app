import { appFetch } from './app-fetch.ts';
import { parseServerResume, type ServerResume, type ServerResumeAnswer } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import type { ListedTurn, ServerResumesRepository } from '../domain/repositories.ts';

// GET/PUT/DELETE /gateway/v1/chat/resumes and GET /gateway/v1/chat/turns through the backend proxy. A refusal's body
// ({error, code, resume?}) is read here, so the card can show the code in plain words and the intent as it is now.
export function createHttpServerResumesRepository({ fetcher = appFetch, basePath = '/gateway/v1' }: {
  fetcher?: typeof fetch; basePath?: string;
} = {}): ServerResumesRepository {
  const url = (config: MobileConnectionConfig, path: string) => `${config.baseUrl.replace(/\/+$/, '')}${basePath}${path}`;
  const auth = (config: MobileConnectionConfig) => ({ Authorization: `Bearer ${config.deviceToken}` });

  async function getJson(config: MobileConnectionConfig, path: string): Promise<unknown> {
    const response = await fetcher(url(config, path), { method: 'GET', headers: auth(config) });
    if (!response.ok) throw new Error(`Sunucu yanıtı: ${response.status}`);
    return response.json();
  }

  async function change(config: MobileConnectionConfig, method: 'PUT' | 'DELETE', limitTurnId: string, body?: unknown): Promise<ServerResumeAnswer> {
    let response: Response;
    try {
      response = await fetcher(url(config, `/chat/resumes/${encodeURIComponent(limitTurnId)}`), {
        method,
        headers: { ...auth(config), ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}) },
        ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      });
    } catch {
      return { ok: false, status: 0, code: 'unreachable' };
    }
    let raw: unknown = null;
    try { raw = await response.json(); } catch { /* A body that is not JSON: the status alone. */ }
    if (response.ok) {
      const resume = parseServerResume(raw);
      return resume ? { ok: true, resume } : { ok: false, status: response.status, code: 'unknown' };
    }
    const refusal = (raw ?? {}) as { code?: unknown; resume?: unknown };
    const resume = parseServerResume(refusal.resume);
    return { ok: false, status: response.status, code: typeof refusal.code === 'string' && refusal.code ? refusal.code : 'unknown',
      ...(resume ? { resume } : {}) };
  }

  return {
    async list(config) {
      const raw = await getJson(config, '/chat/resumes');
      return Array.isArray(raw) ? raw.flatMap((entry) => { const parsed = parseServerResume(entry); return parsed ? [parsed] : []; }) : [];
    },
    update: (config, limitTurnId, body) => change(config, 'PUT', limitTurnId, { enabled: body.enabled, revision: body.revision }),
    cancel: (config, limitTurnId) => change(config, 'DELETE', limitTurnId),
    async turns(config) {
      const raw = await getJson(config, '/chat/turns');
      return Array.isArray(raw) ? raw.flatMap(listedTurn) : [];
    },
  };
}

const text = (value: unknown): value is string => typeof value === 'string' && value !== '';

function listedTurn(raw: unknown): ListedTurn[] {
  if (typeof raw !== 'object' || raw === null) return [];
  const r = raw as Record<string, unknown>;
  if (!text(r.turn_id) || typeof r.state !== 'string') return [];
  const waiting = (r.awaiting_approval as { count?: unknown } | null | undefined)?.count;
  return [{
    turnId: r.turn_id, state: r.state,
    awaitingApproval: typeof waiting === 'number' && Number.isSafeInteger(waiting) && waiting > 0 ? waiting : 0,
    ...(text(r.conversation_id) ? { conversationId: r.conversation_id } : {}),
    ...(text(r.auto_resume) ? { autoResume: r.auto_resume } : {}),
    ...(text(r.client_message_id) ? { clientMessageId: r.client_message_id } : {}),
  }];
}
