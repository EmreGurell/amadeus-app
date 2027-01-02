import type { ApprovalAnswerOptions, ApprovalDecisionChoice, ChatStreamEvent, ChatTransport, ChatTurnRequest } from '../domain/chat-transport.ts';
import { throwIfAborted } from './abort.ts';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { ApprovalGoneError, NotAllowedError } from '../domain/errors.ts';
import { parseNdjson, readerToChunks } from './ndjson.ts';

export class ChatCursorExpiredError extends Error {
  constructor(message = 'Sohbet imlecinin süresi doldu') {
    super(message);
    this.name = 'ChatCursorExpiredError';
  }
}

// 409 on start: the gateway still runs the conversation's previous turn (e.g. right after a stop).
export class ChatConflictError extends Error {
  constructor(message = 'Sohbet başka bir tur çalıştırıyor') {
    super(message);
    this.name = 'ChatConflictError';
  }
}

// Desktop lib/plan-approval.ts planAnswerBody: the mode only with "once", a trimmed note only with "deny"; an empty one is left out.
export function approvalAnswerBody(decision: ApprovalDecisionChoice, options?: ApprovalAnswerOptions): Record<string, string> {
  if (decision === 'always') return { decision };
  if (decision === 'once') return options?.mode ? { decision, mode: options.mode } : { decision };
  const message = options?.message?.trim();
  return message ? { decision, message } : { decision };
}

export function createHttpChatTransport({ fetcher, basePath = '/gateway/v1' }: {
  fetcher: typeof fetch;
  basePath?: string;
}): ChatTransport {
  const prefix = basePath.replace(/\/+$/, '');
  // An answer to a card (approval or question): 404 means nobody waits on it any more.
  async function postAnswer(config: MobileConnectionConfig, path: string, body: unknown) {
    const response = await fetcher(`${config.baseUrl.replace(/\/+$/, '')}${prefix}${path}`,
      { method: 'POST', headers: { Authorization: `Bearer ${config.deviceToken}`, 'Content-Type': 'application/json' },
        body: JSON.stringify(body) });
    if (response.status === 404) throw new ApprovalGoneError();
    if (!response.ok) {
      let message = `Sunucu yanıtı: ${response.status}`;
      try {
        const parsed = await response.json() as { message?: unknown; error?: unknown };
        if (typeof parsed.message === 'string') message = parsed.message;
        else if (typeof parsed.error === 'string') message = parsed.error;
      } catch { /* Keep the status text when the body is not JSON. */ }
      throw response.status === 403 ? new NotAllowedError(message) : new Error(message);
    }
  }
  async function open(config: MobileConnectionConfig, path: string, init: RequestInit, signal?: AbortSignal) {
    const response = await fetcher(`${config.baseUrl.replace(/\/+$/, '')}${prefix}${path}`, {
      ...init,
      signal,
      headers: { ...init.headers, Authorization: `Bearer ${config.deviceToken}`, Accept: 'application/x-ndjson' },
    });
    if (!response.ok) {
      let message = `Sunucu yanıtı: ${response.status}`;
      try {
        const body = await response.json() as { message?: unknown; error?: unknown };
        if (typeof body.message === 'string') message = body.message;
        else if (typeof body.error === 'string') message = body.error;
      } catch { /* Use status when the error body is not JSON. */ }
      if (response.status === 403) throw Object.assign(new NotAllowedError(message), { status: 403 });
      if (response.status === 410) throw new ChatCursorExpiredError(message);
      throw response.status === 409 ? new ChatConflictError(message) : Object.assign(new Error(message), { status: response.status });
    }
    if (!response.body) throw new Error('Sunucu akış gövdesi döndürmedi');
    const body = response.body;
    async function* events(): AsyncGenerator<ChatStreamEvent> {
      const reader = body.getReader();
      const abort = () => { void reader.cancel().catch(() => {}); };
      signal?.addEventListener('abort', abort, { once: true });
      try {
        throwIfAborted(signal);
        for await (const event of parseNdjson(readerToChunks(reader))) {
          throwIfAborted(signal);
          yield event as ChatStreamEvent;
        }
        throwIfAborted(signal);
      } finally {
        signal?.removeEventListener('abort', abort);
        // Also covers an already-aborted signal before iteration begins.
        if (body.locked) {
          try { await reader.cancel(); } finally { reader.releaseLock(); }
        }
      }
    }
    return { turnId: response.headers.get('X-Amadeus-Turn-Id') ?? undefined, events: events() };
  }
  const begin = (config: MobileConnectionConfig, request: ChatTurnRequest, signal?: AbortSignal) => open(config, '/chat/stream', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(request),
  }, signal);
  return {
    async start(config, request, signal) {
      try { return await begin(config, request, signal); }
      catch (error) {
        // An Amadeus from before phones had the other modes refuses them: the turn then runs asking every time.
        if (!(error instanceof NotAllowedError) || !request.approval_mode || request.approval_mode === 'ask') throw error;
        return begin(config, { ...request, approval_mode: 'ask' }, signal);
      }
    },
    async setApprovalMode(config, cliSessionId, mode) {
      const url = `${config.baseUrl.replace(/\/+$/, '')}${prefix}/chat/approval-mode`;
      const headers = { Authorization: `Bearer ${config.deviceToken}` };
      const check = (response: Response) => {
        if (response.status === 403) throw new NotAllowedError();
        if (!response.ok) throw new Error(`Sunucu yanıtı: ${response.status}`);
        return response;
      };
      // The gateway names the chat by an id of its own.
      const found = await check(await fetcher(`${url}?cli_session_id=${encodeURIComponent(cliSessionId)}`, { method: 'GET', headers })).json() as { session_id?: string };
      if (!found.session_id) return;
      check(await fetcher(url, { method: 'POST', headers: { ...headers, 'Content-Type': 'application/json' }, body: JSON.stringify({ session_id: found.session_id, mode }) }));
    },
    resume: (config, turnId, afterSeq, signal) => open(config,
      `/chat/turns/${encodeURIComponent(turnId)}/events?after=${afterSeq}`, { method: 'GET' }, signal),
    async decideApproval(config, approvalId, decision, options) {
      await postAnswer(config, `/harness/approvals/${encodeURIComponent(approvalId)}`, approvalAnswerBody(decision, options)).catch((error: unknown) => {
        // An older Amadeus takes only "once" and "deny" from a phone.
        throw decision === 'always' && error instanceof NotAllowedError ? new NotAllowedError() : error;
      });
    },
    async answerQuestion(config, approvalId, body) {
      await postAnswer(config, `/harness/approvals/${encodeURIComponent(approvalId)}/answer`, body);
    },
    async cancel(config, turnId) {
      const response = await fetcher(
        `${config.baseUrl.replace(/\/+$/, '')}${prefix}/chat/turns/${encodeURIComponent(turnId)}/cancel`,
        { method: 'POST', headers: { Authorization: `Bearer ${config.deviceToken}` } });
      // 404: the turn already finished or expired, so there is nothing left to stop.
      if (!response.ok && response.status !== 404) throw new Error(`Sunucu yanıtı: ${response.status}`);
    },
    async ack(config, turnId) {
      const response = await fetcher(
        `${config.baseUrl.replace(/\/+$/, '')}${prefix}/chat/turns/${encodeURIComponent(turnId)}/ack`,
        { method: 'POST', headers: { Authorization: `Bearer ${config.deviceToken}` } });
      // 404 / 410: already acked (by another client) and released.
      if (!response.ok && response.status !== 404 && response.status !== 410) throw new Error(`Sunucu yanıtı: ${response.status}`);
    },
  };
}
