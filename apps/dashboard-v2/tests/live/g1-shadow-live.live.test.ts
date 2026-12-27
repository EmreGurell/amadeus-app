// Opt-in canlı kontrol: G1_LIVE=1 ile, izole bir backend + gateway(-chat-journal) + Ollama'ya karşı.
// UI'nin akışını taklit eder (stream -> transcriptReducer -> backend'e kaydet) ve ardından
// gölge okumanın (defter -> projeksiyon) backend geçmişiyle eşleştiğini doğrular.
// Varsayılan `vitest run` bunu çalıştırmaz (dosya adı *.live.test.ts, config dışı).
import { compareProjection, decideHistorySource, projectJournalRows, readJournalItems } from "@/lib/chat-journal-read";
import { emptyTranscript, toWire, transcriptReducer, type StreamEvent, type TranscriptState, type WireItem } from "@/lib/transcript";

const GATEWAY = process.env.G1_GATEWAY ?? "http://127.0.0.1:8911";
const BACKEND = process.env.G1_BACKEND ?? "http://127.0.0.1:3911";
const TOKEN = process.env.G1_TOKEN ?? "g1live-token";
const auth = { Authorization: `Bearer ${TOKEN}`, "Content-Type": "application/json" };

async function backend<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(`${BACKEND}${path}`, { method, headers: auth, body: body === undefined ? undefined : JSON.stringify(body) });
  if (!res.ok) throw new Error(`backend ${method} ${path}: ${res.status}`);
  return res.json() as Promise<T>;
}

async function turn(sessionId: number, cliId: string, typed: string, history: string, state: TranscriptState,
  options: { stopAfterFirstText?: boolean } = {}): Promise<TranscriptState> {
  const clientMessageId = crypto.randomUUID();
  let next = transcriptReducer(state, { type: "user", id: clientMessageId, text: typed });
  const res = await fetch(`${GATEWAY}/v1/chat/stream`, { method: "POST", headers: auth, body: JSON.stringify({
    brand: "ollama", account_id: "ollama-qwen3-8b", model: "qwen3:8b", session_id: cliId, approval_mode: "ask",
    prompt: history ? `${history}\n\nKullanıcı: ${typed}` : typed, display_prompt: typed, skill_ids: [],
    conversation_id: `chat-${sessionId}`, client_message_id: clientMessageId }) });
  if (!res.ok || !res.body) throw new Error(`stream ${res.status}`);
  const turnId = res.headers.get("X-Amadeus-Turn-Id");
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  let stopped = false;
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    let at: number;
    while ((at = buffer.indexOf("\n")) >= 0) {
      const line = buffer.slice(0, at); buffer = buffer.slice(at + 1);
      if (!line.trim()) continue;
      const event = JSON.parse(line) as StreamEvent;
      next = transcriptReducer(next, { type: "event", id: turnId && event.seq !== undefined ? `turn:${turnId}:${event.seq}` : crypto.randomUUID(), event });
      if (options.stopAfterFirstText && !stopped && event.type === "text" && turnId) {
        stopped = true;
        await fetch(`${GATEWAY}/v1/chat/turns/${turnId}/cancel`, { method: "POST", headers: auth });
        next = transcriptReducer(next, { type: "event", id: crypto.randomUUID(), event: { type: "user_stopped" } });
      }
    }
  }
  if (turnId) await fetch(`${GATEWAY}/v1/chat/turns/${turnId}/ack`, { method: "POST", headers: auth }).catch(() => undefined);
  await backend("PUT", `/chat/sessions/${sessionId}/messages`, toWire(next.items));
  return next;
}

const describeItems = (items: WireItem[]) => items.map((item, i) => `${i}:${item.kind}:${item.id ?? "-"}:${(item.text ?? "").length}`);

describe.skipIf(!process.env.G1_LIVE)("gölge okuma, canlı yığına karşı", () => {
  const cases: { name: string; prompts: string[]; stopFirst?: boolean }[] = [
    { name: "iki tur", prompts: ["Tek kelimeyle selam ver.", "Şimdi 'tamam' de."] },
    { name: "üç tur", prompts: ["1+1 kaç? Sadece sayı.", "2+2 kaç? Sadece sayı.", "Hangi sayıları sordum? Kısa."] },
    { name: "durdurulan tur", prompts: ["Bana 1'den 40'a kadar sayıları tek tek yaz."], stopFirst: true },
  ];
  it.each(cases)("$name: defter projeksiyonu backend geçmişiyle eşleşir", async ({ prompts, stopFirst }) => {
    const created = await backend<{ id: number }>("POST", "/chat/sessions", { brand: "ollama", account_id: "ollama-qwen3-8b",
      model: "qwen3:8b", title: "g1 live", cli_session_id: `local-ollama-${crypto.randomUUID()}` });
    const cliId = `local-ollama-${crypto.randomUUID()}`;
    let state = emptyTranscript;
    let history = "";
    for (const prompt of prompts) {
      state = await turn(created.id, cliId, prompt, history, state, { stopAfterFirstText: stopFirst });
      history += `${history ? "\n" : ""}Kullanıcı: ${prompt}`;
    }
    const stored = await backend<WireItem[]>("GET", `/chat/sessions/${created.id}/messages`);
    const rows = await readJournalItems(async (method, path) => {
      const res = await fetch(`${GATEWAY}${path}`, { method, headers: auth });
      return res.json();
    }, `chat-${created.id}`);
    expect(rows).not.toBeNull();
    const projected = projectJournalRows(rows);
    const result = compareProjection(stored, projected);
    if (!result.equal) {
      console.log("BACKEND  ", describeItems(stored.filter((i) => i.kind !== "approval")).join(" | "));
      console.log("PROJECTED", describeItems(projected).join(" | "));
      console.log("FIRSTDIFF", JSON.stringify(result.firstDiff));
    }
    expect(result).toMatchObject({ equal: true });

    // R2: karar defterden çizmeyi seçmeli; çizilen öğeler backend'inkilerle (kimlik dahil) aynı satırları üretmeli.
    const decision = await decideHistorySource({ sessionId: created.id, items: stored, enabled: true, isTurnActive: () => false,
      meta: { apiVersion: 1, minClientApi: 1, capabilities: ["chat.journal"], gatewayVersion: "live" },
      send: async (method, path) => (await fetch(`${GATEWAY}${path}`, { method, headers: auth })).json(),
      log: (message) => console.log(message) });
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => [item.id, item.kind, item.text ?? null])).toEqual(stored.map((item) => [item.id, item.kind, item.text ?? null]));
  }, 240_000);
});
