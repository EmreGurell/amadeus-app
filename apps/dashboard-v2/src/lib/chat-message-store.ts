import type { WireItem } from "./transcript";
import { t } from "@amadeus/chat-core/i18n";

// What the backend answers to a save, and what the next incremental save is
// checked against: how many rows are stored and the id of the last one.
export interface MessageHead {
  count: number;
  last_id: number | null;
}

// What this client loaded or last submitted, normalized for wire defaults. These
// lines are also the three-way merge baseline; never replace them with remote
// edits the local transcript has not adopted. mergeOnly means the head cannot
// be used for an incremental save (unknown head or divergent server history).
export interface SavedTranscript {
  lines: string[];
  lastId: number | null;
  mergeOnly?: boolean;
}

export type SavedTranscripts = Map<number, SavedTranscript>;
export type MessageSender = (method: "GET" | "PUT" | "PATCH", path: string, body?: unknown) => Promise<unknown>;

// Chats whose last save is remembered; the oldest is forgotten first. A forgotten
// chat needs a fresh snapshot on its next save.
const MAX_REMEMBERED_CHATS = 8;
const MAX_SAVE_ATTEMPTS = 3;

export function commonPrefixLength(left: string[], right: string[]): number {
  let length = 0;
  while (length < left.length && length < right.length && left[length] === right[length]) length += 1;
  return length;
}

function readHead(response: unknown): MessageHead | null {
  if (typeof response !== "object" || response === null) return null;
  const { count, last_id: lastId } = response as Partial<MessageHead>;
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) return null;
  if (lastId !== null && (typeof lastId !== "number" || !Number.isSafeInteger(lastId) || lastId < 1)) return null;
  if ((count === 0) !== (lastId === null)) return null;
  return { count, last_id: lastId };
}

function cacheTranscript(saved: SavedTranscripts, sessionId: number, transcript: SavedTranscript): void {
  saved.delete(sessionId); // re-inserted last, so Map order is least- to most-recently saved
  saved.set(sessionId, transcript);
  while (saved.size > MAX_REMEMBERED_CHATS) {
    const oldest = saved.keys().next().value;
    if (oldest === undefined) break;
    saved.delete(oldest);
  }
}

function remember(saved: SavedTranscripts, sessionId: number, lines: string[], head: MessageHead | null, mergeOnly = false, storedCount = lines.length): void {
  // A missing head requires a fresh snapshot next time, never an unchecked replace.
  if (head === null || head.count !== storedCount) {
    cacheTranscript(saved, sessionId, { lines, lastId: null, mergeOnly: true });
    return;
  }
  cacheTranscript(saved, sessionId, { lines, lastId: head.last_id, mergeOnly });
}

function assertIds(items: WireItem[]): void {
  if (items.some((item) => !item || typeof item.id !== "string" || !item.id)) {
    throw new Error(t("Sohbet mesajlarının kalıcı kimlikleri okunamadı; kayıt yapılmadı."));
  }
}

function transcriptLines(items: WireItem[]): string[] {
  // GET omits undefined input while toWire uses null; key order and those
  // defaults must not turn an otherwise identical prefix into a merge-only chat.
  return items.map((item) => JSON.stringify({
    id: item.id, kind: item.kind, text: item.text ?? null, tool: item.tool ?? null,
    input: item.input ?? null, output: item.output ?? null, is_error: item.is_error ?? null,
    cost_usd: item.cost_usd ?? null, input_tokens: item.input_tokens ?? null,
    output_tokens: item.output_tokens ?? null, attachments: item.attachments,
  }));
}

export function rememberLoadedMessages(saved: SavedTranscripts, sessionId: number, items: WireItem[]): void {
  assertIds(items);
  cacheTranscript(saved, sessionId, { lines: transcriptLines(items), lastId: null, mergeOnly: true });
}

// Keep server order and remote edits. An existing local id can be updated only
// when the server still matches this client's baseline; unseen ids are appended.
// Equal server/local items acknowledge a write even if its response was lost.
function mergeMessages(server: WireItem[], local: WireItem[], baselineLines?: string[]): { items: WireItem[]; conflicted: boolean } {
  const baseline = new Map(baselineLines?.map((line) => [(JSON.parse(line) as WireItem).id, line]));
  const localLines = transcriptLines(local);
  const localById = new Map(local.map((item, index) => [item.id, { item, line: localLines[index] }]));
  let conflicted = false;
  const serverLines = transcriptLines(server);
  const ids = new Set(server.map((item) => item.id));
  const merged = server.map((item, index) => {
    const original = baseline.get(item.id);
    const edited = localById.get(item.id);
    if (!edited || edited.line === serverLines[index] || edited.line === original) return item;
    if (serverLines[index] === original) return edited.item;
    conflicted = true;
    return item;
  });
  for (const item of local) {
    if (ids.has(item.id)) continue;
    ids.add(item.id);
    merged.push(item);
  }
  return { items: merged, conflicted };
}

// Known heads keep ordinary saves incremental, including intentional tail edits.
// Unknown or conflicting heads must be re-read before a guarded patch. After a
// merge, local state may still omit remote items, so keep merging on later saves.
export async function saveMessages(options: {
  sessionId: number;
  messages: WireItem[];
  saved: SavedTranscripts;
  send: MessageSender;
  isConflict: (error: unknown) => boolean;
}): Promise<void> {
  const { sessionId, messages, saved, send, isConflict } = options;
  const path = `/chat/sessions/${sessionId}/messages`;
  assertIds(messages);
  const lines = transcriptLines(messages);
  let known = saved.get(sessionId);
  // Retain the baseline across 409 retries even though the cached head is stale.
  const baselineLines = known?.lines;
  const reportConflict = (conflicted: boolean) => {
    if (conflicted) throw new Error(t("Sohbet öğesi başka bir istemcide değişti; sunucudaki sürüm korundu ve yerel düzenleme kaydedilmedi."));
  };

  for (let attempt = 0; attempt < MAX_SAVE_ATTEMPTS; attempt += 1) {
    let nextMessages = messages;
    let nextLines = lines;
    let head: MessageHead;
    let prefix: number;
    let mergeOnly = false;
    let conflicted = false;
    if (known && !known.mergeOnly) {
      head = { count: known.lines.length, last_id: known.lastId };
      prefix = commonPrefixLength(known.lines, lines);
      if (prefix === lines.length && lines.length === known.lines.length) return;
    } else {
      const response = await send("GET", `${path}/snapshot`);
      const freshHead = readHead(response);
      const items = (response as { items?: WireItem[] } | null)?.items;
      if (!freshHead || !Array.isArray(items) || items.length !== freshHead.count) {
        throw new Error(t("Sohbetin güncel kayıt başlığı okunamadı; kayıt yapılmadı."));
      }
      assertIds(items);
      head = freshHead;
      const merged = mergeMessages(items, messages, baselineLines);
      nextMessages = merged.items;
      conflicted = merged.conflicted;
      nextLines = transcriptLines(nextMessages);
      prefix = commonPrefixLength(transcriptLines(items), nextLines);
      mergeOnly = nextLines.length !== lines.length || nextLines.some((line, index) => line !== lines[index]);
      if (prefix === items.length && nextMessages.length === items.length) {
        remember(saved, sessionId, lines, head, mergeOnly, nextLines.length);
        reportConflict(conflicted);
        return;
      }
    }
    try {
      const response = await send("PATCH", path, {
        from_seq: prefix,
        expected_count: head.count,
        expected_last_id: head.last_id,
        items: nextMessages.slice(prefix),
      });
      remember(saved, sessionId, lines, readHead(response), mergeOnly, nextLines.length);
      reportConflict(conflicted);
      return;
    } catch (error) {
      if (!isConflict(error)) throw error;
      if (baselineLines) cacheTranscript(saved, sessionId, { lines: baselineLines, lastId: null, mergeOnly: true });
      else saved.delete(sessionId);
      known = undefined;
    }
  }

  throw new Error(t("Sohbet başka bir istemcide değişmeye devam ediyor; 3 denemede kaydedilemedi. Lütfen tekrar deneyin."));
}
