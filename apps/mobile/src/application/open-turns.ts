// The turns this phone started and has not stored the end of. They go on at the gateway when the app is closed; the chat
// finds them here when it is opened again. One per chat, under the chat's id in this app.
import type { KeyValueStore } from '../domain/repositories.ts';

const KEY = 'amadeus.open-turns';
// The gateway forgets a finished turn after a day.
const KEPT_MS = 24 * 3_600_000;

type Turns = Record<string, { turn: string; at: number }>;

function parse(raw: string | null, now: number): Turns {
  try {
    const value: unknown = JSON.parse(raw ?? '{}');
    if (typeof value !== 'object' || value === null) return {};
    return Object.fromEntries(Object.entries(value as Turns).filter(([, entry]) => typeof entry?.turn === 'string' && entry.at > now - KEPT_MS));
  } catch { return {}; }
}

export function createOpenTurns(storage: KeyValueStore, now: () => number = Date.now) {
  let turns: Turns = {};
  const loaded = storage.get(KEY).catch(() => null).then((raw) => { turns = { ...parse(raw, now()), ...turns }; });
  const change = async (edit: () => void) => {
    await loaded;
    edit();
    await storage.set(KEY, JSON.stringify(turns)).catch(() => {});
  };
  return {
    async get(chatId: number): Promise<string | null> { await loaded; return turns[chatId]?.turn ?? null; },
    put: (chatId: number, turn: string): Promise<void> => change(() => { turns[chatId] = { turn, at: now() }; }),
    /** `turn`: only when it is still that one. */
    remove: (chatId: number, turn?: string): Promise<void> => change(() => { if (!turn || turns[chatId]?.turn === turn) delete turns[chatId]; }),
  };
}
