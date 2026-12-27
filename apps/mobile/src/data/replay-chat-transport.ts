import type { ChatStreamEvent, ChatTransport } from '../domain/chat-transport.ts';
import { throwIfAborted } from './abort.ts';
import { parseNdjsonLine } from './ndjson.ts';

const defaultSleep = (ms: number): Promise<void> => new Promise(resolve => setTimeout(resolve, ms));

export function parseNdjsonText(text: string): ChatStreamEvent[] {
  return text.split(/\r?\n/).flatMap((line, index) =>
    line.trim() ? [parseNdjsonLine(line, index + 1) as ChatStreamEvent] : []);
}

export function createReplayChatTransport({ fixtures, delayMs = 0, sleep = defaultSleep }: {
  fixtures: Record<string, ChatStreamEvent[]>;
  delayMs?: number;
  sleep?: (ms: number) => Promise<void>;
}): ChatTransport {
  async function* play(events: ChatStreamEvent[], signal?: AbortSignal) {
    throwIfAborted(signal);
    for (let index = 0; index < events.length; index++) {
      throwIfAborted(signal);
      if (index > 0 && delayMs > 0) {
        await new Promise<void>((resolve, reject) => {
          const abort = () => { try { throwIfAborted(signal); } catch (error) { reject(error); } };
          signal?.addEventListener('abort', abort, { once: true });
          Promise.resolve().then(() => sleep(delayMs)).then(resolve, reject)
            .finally(() => signal?.removeEventListener('abort', abort));
        });
      }
      throwIfAborted(signal);
      yield events[index]!;
    }
  }
  return {
    async start(_config, _request, signal) {
      throwIfAborted(signal);
      const turnId = Object.keys(fixtures)[0];
      if (turnId === undefined) throw new Error('Replay fixture bulunamadı');
      return { turnId, events: play(fixtures[turnId]!, signal) };
    },
    async cancel() {},
    async decideApproval() {},
    async resume(_config, turnId, afterSeq, signal) {
      throwIfAborted(signal);
      const events = fixtures[turnId];
      if (!events) throw new Error('Replay turu bulunamadı');
      return { turnId, events: play(events.filter(event => event.seq !== undefined && event.seq > afterSeq), signal) };
    },
  };
}
