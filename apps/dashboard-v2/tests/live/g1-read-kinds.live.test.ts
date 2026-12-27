// Opt-in canlı kontrol (G1_LIVE=1): R2 kararının tür tür davranışını, model OLMADAN doğrular. İzole gateway'in
// PATH'inin başında sahte CLI betikleri olmalı: tests/live/fake-claude.sh ve tests/live/fake-codex.sh dosyalarını bir
// dizine `claude` / `codex` adıyla kopyalayıp o dizini gateway'in PATH'ine koy. Betikler stdin'i tüketip betiklenmiş
// akış basar (kip: /tmp/g1live/mode, codex için /tmp/g1live/mode-codex); gerçek ayrıştırıcı, tur kaydı (seq), görsel
// izleyicisi, ek deposu ve defter yazıcısı çalışır. Yavaş senaryo (hesap beklemesi 5 dk sürer): G1_LIVE_SLOW=1.
// Onay kartı canlıda denenmedi: kartı yanıtlamak kullanıcıya aittir ve köprü ayrı bir yol-erişim politikasına takılır;
// backend kartı hiç saklamadığı ve projeksiyon defter satırını attığı için birim testleri (Go golden satır biçimi) yeterlidir.
import { mkdirSync, rmSync, writeFileSync } from "node:fs";
import { decideHistorySource } from "@/lib/chat-journal-read";
import { emptyTranscript, toWire, transcriptReducer, type StreamEvent, type TranscriptState, type WireItem } from "@/lib/transcript";

const GATEWAY = process.env.G1_GATEWAY ?? "http://127.0.0.1:8911";
const BACKEND = process.env.G1_BACKEND ?? "http://127.0.0.1:3911";
const MODE_FILE = process.env.G1_FAKE_MODE ?? "/tmp/g1live/mode";
const CODEX_MODE_FILE = process.env.G1_FAKE_CODEX_MODE ?? "/tmp/g1live/mode-codex";
const RATELIMIT_USED = "/tmp/g1live/ratelimit-used";
const auth = { Authorization: `Bearer ${process.env.G1_TOKEN ?? "g1live-token"}`, "Content-Type": "application/json" };
const meta = { apiVersion: 1, minClientApi: 1, capabilities: ["chat.journal"], gatewayVersion: "live" };
const send = async (method: "GET" | "POST", path: string, body?: unknown) =>
  (await fetch(`${GATEWAY}${path}`, { method, headers: auth, body: body === undefined ? undefined : JSON.stringify(body) })).json();
const decide = (sessionId: number, items: WireItem[]) =>
  decideHistorySource({ sessionId, items, meta, isTurnActive: () => false, enabled: true, send, log: () => undefined });
const rowOf = (item: WireItem) => [item.id, item.kind, item.text ?? null, item.tool ?? null, item.input ?? null, item.output ?? null,
  item.is_error ?? null, item.attachments ?? null];

interface TurnOptions {
  brand: "claude" | "codex";
  account: string;
  prompt: string;
  // Gateway'e giden ek alanlar (wait_for_account, room_delivered_seq, attachments...).
  extra?: Record<string, unknown>;
  // Yazılan kullanıcı eylemi (room_update, ek); varsayılan düz kullanıcı mesajı.
  user?: { kind?: "room_update"; input?: unknown; attachments?: never[] };
  // Olay görülünce turu durdurur (arayüzün Durdur düğmesi gibi).
  stopOn?: string;
}

async function createSession(brand: string, account: string): Promise<number> {
  const response = await fetch(`${BACKEND}/chat/sessions`, { method: "POST", headers: auth,
    body: JSON.stringify({ brand, account_id: account, title: "g1 kinds", cli_session_id: `fake-${crypto.randomUUID()}` }) });
  const created = await response.json() as { id: number };
  if (!response.ok || typeof created.id !== "number") throw new Error(`oturum oluşturulamadı: ${response.status}`);
  return created.id;
}

// Arayüzün akışını taklit eder: akış -> transcriptReducer -> backend'in tutacağı öğeler (toWire).
async function runTurn(options: TurnOptions): Promise<{ sessionId: number; items: WireItem[]; events: string[] }> {
  const sessionId = await createSession(options.brand, options.account);
  const clientMessageId = crypto.randomUUID();
  let state: TranscriptState = transcriptReducer(emptyTranscript, { type: "user", id: clientMessageId, text: options.prompt, ...options.user } as never);
  const res = await fetch(`${GATEWAY}/v1/chat/stream`, { method: "POST", headers: auth, body: JSON.stringify({ brand: options.brand,
    account_id: options.account, session_id: `fake-${crypto.randomUUID()}`, approval_mode: "ask", prompt: options.prompt,
    display_prompt: options.prompt, skill_ids: [], conversation_id: `chat-${sessionId}`, client_message_id: clientMessageId, ...options.extra }) });
  if (!res.ok || !res.body) throw new Error(`akış açılamadı: ${res.status}`);
  const turnId = res.headers.get("X-Amadeus-Turn-Id");
  const events: string[] = [];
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
      events.push(event.type);
      state = transcriptReducer(state, { type: "event", id: `turn:${turnId}:${event.seq}`, event });
      if (options.stopOn === event.type && !stopped && turnId) {
        stopped = true;
        await new Promise((resolve) => setTimeout(resolve, 500));
        await fetch(`${GATEWAY}/v1/chat/turns/${turnId}/cancel`, { method: "POST", headers: auth });
        state = transcriptReducer(state, { type: "event", id: crypto.randomUUID(), event: { type: "user_stopped" } });
      }
    }
  }
  if (turnId) await fetch(`${GATEWAY}/v1/chat/turns/${turnId}/ack`, { method: "POST", headers: auth }).catch(() => undefined);
  return { sessionId, items: toWire(state.items), events };
}

const setModes = (claude: string, codex = "text") => {
  mkdirSync("/tmp/g1live", { recursive: true });
  writeFileSync(MODE_FILE, claude);
  writeFileSync(CODEX_MODE_FILE, codex);
};
// Hesap beklemesi hesabı 5 dk bekleme durumuna sokar (gateway belleğinde); bu yüzden bekleme senaryoları ayrı hesaplarda koşar.
const claudeTurn = (extra: Partial<TurnOptions> = {}, account = "claude-1") => runTurn({ brand: "claude", account, prompt: "ls çalıştır", ...extra });

const importBody = (items: unknown[], lastId: string) => ({ source: "backend.chat_messages", source_version: 1,
  source_tip: { count: items.length, last_id: lastId }, items });

describe.skipIf(!process.env.G1_LIVE)("R2 kararı, tür tür (sahte CLI, model yok)", () => {
  it("araçsız Claude turu (session + metin + done): defterden çizilir, kimlikler backend'inkiyle aynı", async () => {
    setModes("notools");
    const { sessionId, items } = await claudeTurn();
    expect(items.map((item) => item.kind)).toEqual(["user", "text", "done"]);
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map(rowOf)).toEqual(items.map(rowOf));
  }, 60_000);

  it("araçlı Claude turu (düşünme, metin, iki araç): kimlikler ayrışsa da defterden çizilir, alanlar birebir", async () => {
    setModes("tools");
    const { sessionId, items } = await claudeTurn();
    expect(items.map((item) => item.kind)).toEqual(["user", "thinking", "text", "tool", "tool", "text", "done"]);
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map(rowOf)).toEqual(items.map(rowOf));
    expect(items.filter((item) => item.kind === "tool").map((item) => [item.tool, item.output, item.is_error]))
      .toEqual([["Bash", "a.txt\nb.txt", null], ["Bash", "hata", true]]); // başarılı araçta arayüz is_error'u boş (null) bırakır
  }, 60_000);

  it("hesap beklerken durdurulan tur: defterdeki askıda bekleme kalemi çizimi bozmaz", async () => {
    setModes("ratelimit");
    const { sessionId, items, events } = await claudeTurn({ prompt: "merhaba", extra: { wait_for_account: true }, stopOn: "waiting_account" }, "claude-2");
    expect(events).toContain("waiting_account");
    expect(items.map((item) => item.kind)).toEqual(["user", "stopped"]);
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map((item) => item.kind)).toEqual(["user", "stopped"]);
  }, 90_000);

  it.skipIf(!process.env.G1_LIVE_SLOW)("hesap beklemesi biter, tur devam eder: iki bekleme kalemi defterde kalır, çizim backend'le aynı", async () => {
    setModes("ratelimit-once");
    rmSync(RATELIMIT_USED, { force: true }); // ilk çağrının sınır hatası vermesi için
    const { sessionId, items, events } = await claudeTurn({ prompt: "merhaba", extra: { wait_for_account: true } });
    expect(events.filter((type) => type === "waiting_account").length).toBeGreaterThan(0);
    expect(items.map((item) => item.kind)).toEqual(["user", "text", "done"]);
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map(rowOf)).toEqual(items.map(rowOf));
  }, 600_000);

  it("görsel üretimi (sahte codex + PNG): ek id/ad/mime eşleşir, çizilen öğe backend ekini (boyutlarıyla) taşır", async () => {
    setModes("tools", "image");
    const { sessionId, items } = await runTurn({ brand: "codex", account: "codex-1", prompt: "bir resim çiz" });
    const image = items.find((item) => item.kind === "image");
    expect(image?.attachments?.[0]).toMatchObject({ kind: "image", mime: "image/png", width: 2, height: 2 });
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map(rowOf)).toEqual(items.map(rowOf));
  }, 90_000);

  it("oda güncellemesi: kind ve input backend'den gelir, metin defterle eşleşir", async () => {
    setModes("notools");
    const input = { room_id: "r1", messages: [{ seq: 3, agent_id: "a1", content: "selam" }] };
    const { sessionId, items } = await claudeTurn({ prompt: "Odadan yeni mesajlar var.", user: { kind: "room_update", input },
      extra: { room_delivered_seq: 3 } });
    expect(items[0]).toMatchObject({ kind: "room_update", input });
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items[0]).toMatchObject({ kind: "room_update", input });
    expect(decision.items.map(rowOf)).toEqual(items.map(rowOf));
  }, 60_000);

  it("kullanıcı eki: id listesi eşleşir, çizilen öğe backend ek meta verisini taşır", async () => {
    setModes("notools");
    const upload = await fetch(`${GATEWAY}/v1/attachments`, { method: "POST", body: "merhaba dünya\n",
      headers: { ...auth, "Content-Type": "text/plain", "X-Filename": "not.txt" } });
    const attachment = await upload.json() as { id: string; name: string; kind: string; mime: string; size: number };
    expect(upload.status).toBe(201);
    const { sessionId, items } = await claudeTurn({ prompt: "ekteki dosyaya bak", extra: { attachments: [attachment.id] },
      user: { attachments: [attachment] as never[] } });
    expect(items[0].attachments?.[0]).toMatchObject({ id: attachment.id, name: "not.txt" });
    const decision = await decide(sessionId, items);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items[0].attachments).toEqual(items[0].attachments);
  }, 60_000);

  it("eski sohbet import'u: metin, araç, görsel ve ek defterden çizilir; kesilen uzun metin backend'e düşer", async () => {
    const base = Math.floor(Date.now() % 1_000_000) * 10 + 100_000_000;
    const image = { id: "a1", name: "i.png", kind: "image", mime: "image/png", size: 73, width: 2, height: 2 };
    const text = { id: "a2", name: "n.txt", kind: "text", mime: "text/plain", size: 5 };
    const histories: Record<string, { items: unknown[]; source: string; reason: string }> = {
      plain: { source: "journal", reason: "journal", items: [{ id: crypto.randomUUID(), kind: "user", text: "selam" },
        { id: "turn:old:2", kind: "text", text: "merhaba" }, { id: "turn:old:9", kind: "done", cost_usd: 0.5, input_tokens: 3, output_tokens: 4 }] },
      tool: { source: "journal", reason: "journal", items: [{ id: crypto.randomUUID(), kind: "user", text: "x" },
        { id: "turn:old:5", kind: "tool", tool: "Bash", input: { command: "ls" }, output: "ok", is_error: false },
        { id: "turn:old:8", kind: "tool", tool: "Bash", input: { command: "x" }, output: "hata", is_error: true }] },
      image: { source: "journal", reason: "journal", items: [{ id: crypto.randomUUID(), kind: "user", text: "x" },
        { id: "turn:old:5", kind: "image", text: "resim", attachments: [image] }] },
      attachment: { source: "journal", reason: "journal", items: [{ id: crypto.randomUUID(), kind: "user", text: "x", attachments: [text] },
        { id: "turn:old:5", kind: "text", text: "y" }] },
      long: { source: "backend", reason: "unproven", items: [{ id: crypto.randomUUID(), kind: "user", text: "x" },
        { id: "turn:old:5", kind: "text", text: "ş".repeat(300_000) }] },
    };
    let offset = 0;
    for (const [name, history] of Object.entries(histories)) {
      const session = base + offset++;
      const imported = await send("POST", `/v1/chat/conversations/chat-${session}/import`, importBody(history.items, "last")) as { imported?: boolean };
      expect([name, imported.imported]).toEqual([name, true]);
      const decision = await decide(session, history.items as WireItem[]);
      expect([name, decision.source, decision.reason]).toEqual([name, history.source, history.reason]);
      if (history.source === "journal") expect(decision.items.map(rowOf)).toEqual((history.items as WireItem[]).map(rowOf));
    }
  }, 90_000);
});
