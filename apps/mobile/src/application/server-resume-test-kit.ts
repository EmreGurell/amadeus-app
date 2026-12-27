// Test doubles for the automatic-resume tests (VPS-3): an in-memory backend transcript with the real head guard, and a
// transport that serves a server turn's events and records acks. Imported by *.test.ts only.
import { parseServerResume, toWire, type ServerResume, type TranscriptItem, type WireItem } from '@amadeus/chat-core';
import type { ChatStreamEvent, ChatTransport, ChatTurnRequest } from '../domain/chat-transport.ts';
import type { TranscriptHead } from '../domain/entities.ts';
import { TranscriptConflictError } from '../domain/errors.ts';
import type { ListedTurn } from '../domain/repositories.ts';

export const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
export const LIMIT = 'turn-ap-00000000000000a1';
export const FIRED = 'turn-ap-00000000000000b2';
export const SESSION = 7;

/** A chat whose last turn (LIMIT) ended on a usage limit, as the phone stored it. */
export const limitedChat = (): TranscriptItem[] => [
  { id: 'u1', kind: 'user', text: 'Raporu yaz' },
  { id: `turn:${LIMIT}:2`, kind: 'text', text: 'Başladım' },
  { id: `turn:${LIMIT}:3`, kind: 'error', text: 'limit', code: 'usage_limit', retryAt: '2026-12-02T11:00:00Z', retrySource: 'provider' },
];

export function backend(initial: TranscriptItem[] = limitedChat()) {
  const stored: WireItem[] = toWire(initial);
  const appends: WireItem[][] = [];
  let lastId = 100 + stored.length;
  let interleave: WireItem[] | null = null;
  const messages = {
    list: async () => stored.map((item) => ({ ...item })),
    snapshot: async () => ({ count: stored.length, lastId: stored.length ? lastId : null, itemIds: stored.flatMap((item) => (item.id ? [item.id] : [])) }),
    append: async (_c: unknown, _id: number, expected: TranscriptHead, items: WireItem[]) => {
      // Another client writes first, once (the desktop recovering the same turn).
      if (interleave) { stored.push(...interleave); lastId += interleave.length; interleave = null; }
      if (expected.count !== stored.length || expected.lastId !== (stored.length ? lastId : null)) throw new TranscriptConflictError();
      appends.push(items);
      stored.push(...items);
      lastId += items.length;
    },
  };
  const library = { sessions: async () => [], projects: async () => [], repoPath: async () => null, createSession: async () => { throw new Error('no'); } };
  return { stored, appends, messages, library, writeFirst: (items: WireItem[]) => { interleave = items; } };
}

async function* events(list: ChatStreamEvent[], gate?: Promise<void>) {
  for (const event of list) { if (gate && event.type === 'done') await gate; yield event; }
}

export const resumeReply: ChatStreamEvent[] = [
  { type: 'session', seq: 1, session_id: 'g1', cli_session_id: 'cli1' },
  { type: 'text', seq: 2, delta: 'Devam ' }, { type: 'text', seq: 3, delta: 'ediyorum' },
  { type: 'done', seq: 4 },
];

// hangFirstRead: the first read never answers, not even to its abort signal (kept in `signals`).
export function transport(options: { reply?: ChatStreamEvent[]; failFirstRead?: boolean; hangFirstRead?: boolean; gate?: Promise<void>; dropAfter?: number } = {}) {
  const acks: string[] = [];
  const canceled: string[] = [];
  const resumes: { turnId: string; afterSeq: number }[] = [];
  const requests: ChatTurnRequest[] = [];
  const signals: AbortSignal[] = [];
  const reply = options.reply ?? resumeReply;
  const chat: ChatTransport = {
    async start(_c, request) { requests.push(request); return { turnId: 'turn-ap-0000000000000c03', events: events([{ type: 'done', seq: 1 }]) }; },
    async cancel(_c, turnId) { canceled.push(turnId); },
    async decideApproval() {},
    async resume(_c, turnId, afterSeq, signal) {
      resumes.push({ turnId, afterSeq });
      if (signal) signals.push(signal);
      if (options.hangFirstRead && resumes.length === 1) return new Promise<never>(() => {});
      if (options.failFirstRead && resumes.length === 1) throw new Error('Sunucu yanıtı: 502');
      if (options.dropAfter !== undefined) {
        if (afterSeq > 0) throw new Error('offline');
        return { turnId, events: (async function* () { for (const e of reply.slice(0, options.dropAfter)) yield e; throw new Error('drop'); })() };
      }
      return { turnId, events: events(reply.filter((event) => (event.seq ?? 0) > afterSeq), options.gate) };
    },
    async ack(_c, turnId) { acks.push(turnId); },
  };
  return { chat, acks, canceled, resumes, requests, signals };
}

export const intent = (over: Record<string, unknown> = {}): ServerResume => parseServerResume({
  chat_id: 'gw-chat', conversation_id: `chat-${SESSION}`, limit_turn_id: LIMIT, status: 'fired', fire_at: '2026-12-02T11:00:00Z',
  retry_at: '2026-12-02T11:00:00Z', retry_source: 'provider', unattended: false, asks_approval: true, fired_turn_id: FIRED,
  client_message_id: `resume:${LIMIT}`, revision: 4, created_at: '2026-12-02T08:00:00Z', changed_at: '2026-12-02T11:00:01Z', ...over,
})!;

export const listed = (over: Partial<ListedTurn> = {}): ListedTurn => ({
  turnId: FIRED, state: 'running', conversationId: `chat-${SESSION}`, autoResume: 'continue', clientMessageId: `resume:${LIMIT}`,
  awaitingApproval: 0, ...over,
});

export const flush = async () => { for (let i = 0; i < 50; i += 1) await new Promise<void>((resolve) => setImmediate(resolve)); };
