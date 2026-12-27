// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { resetLegacyImportAttemptsForTests } from "@/lib/chat-legacy-import";
import { JOURNAL_READ_FLAG, JOURNAL_SHADOW_READ_FLAG, resetShadowReadAttemptsForTests } from "@/lib/chat-journal-read";
import { saveMessages } from "@/lib/chat-message-store";
import { savedTranscripts } from "@/lib/chat-turn-persistence";
import { toWire } from "@/lib/transcript";
import { GatewayMetaContext } from "@/lib/gateway-compat";
import type { GatewayMeta } from "@/lib/gateway-compat";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
// Zaman aşımı testleri gerçek 2 sn beklemesin.
vi.mock("@/lib/chat-journal-read", async () => ({ ...(await vi.importActual<typeof import("@/lib/chat-journal-read")>("@/lib/chat-journal-read")), JOURNAL_READ_TIMEOUT_MS: 80 }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

const row: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-1", title: "First",
  created_at: "2026-10-25T10:00:00.000Z", parent_session_id: null,
};
const SESSIONS = [row]; // a stable list: a new array each render would reload the chat forever
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
const wire = (id: string, kind: string, text: string): WireItem => ({ id, kind, text, tool: null, input: null,
  output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null });
const stored = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam")];
const meta = (capabilities: string[]): GatewayMeta => ({ apiVersion: 1, minClientApi: 1, capabilities, gatewayVersion: "x" });

let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let gatewayAnswers: Record<string, unknown>;

function Harness({ sessionId }: { sessionId: number | null }) {
  state = useChatSession({ approvalModeRef, sessionId, draftId: 1, sessions: SESSIONS, projects: [],
    onSessionCreated: vi.fn(), onSessionsChanged: vi.fn() });
  return null;
}
function mount(value: GatewayMeta | null, sessionId: number | null = row.id) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<GatewayMetaContext.Provider value={value}><Harness sessionId={sessionId} /></GatewayMetaContext.Provider>));
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
const gatewayCalls = () => mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway");
const callKeys = () => gatewayCalls().map((call) => `${call[1]} ${String(call[2]).split("?")[0]}`);

beforeEach(() => {
  localStorage.clear();
  resetSessionSlotsForTests();
  resetLegacyImportAttemptsForTests();
  resetShadowReadAttemptsForTests();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  state = null;
  gatewayAnswers = {
    "GET /v1/chat/conversations/chat-12/items": { ok: true, epoch: 1, rows: [], has_more: false },
    "POST /v1/chat/conversations/chat-12/import": { ok: true, imported: true },
  };
  mocks.apiJson.mockImplementation((service: string, method: string, path: string) => {
    if (service === "gateway") {
      const answer = gatewayAnswers[`${method} ${path.split("?")[0]}`];
      return answer instanceof Error ? Promise.reject(answer) : Promise.resolve(answer);
    }
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...stored]);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

const journalRows = [
  { epoch: 1, seq: 1, kind: "user_message", client_message_id: "u1", data: { text: "merhaba" } },
  { epoch: 1, seq: 2, kind: "item", item_id: "turn:t1:2", revision: 1, data: { type: "text", status: "completed", text: "selam" } },
];
const enable = () => localStorage.setItem(JOURNAL_SHADOW_READ_FLAG, "1");
const itemsCalls = () => callKeys().filter((key) => key === "GET /v1/chat/conversations/chat-12/items");

describe("journal shadow read from the chat session hook", () => {
  it("reads the journal only after the legacy import step, and draws nothing from it", async () => {
    enable();
    const info = vi.spyOn(console, "info").mockImplementation(() => undefined);
    // The head probe sees an empty journal (so the import runs); the shadow read then sees the imported rows.
    let reads = 0;
    mocks.apiJson.mockImplementation((service: string, method: string, path: string) => {
      if (service === "gateway") {
        if (method === "POST") return Promise.resolve({ ok: true, imported: true });
        reads += 1;
        return Promise.resolve({ ok: true, epoch: 1, rows: reads === 1 ? [] : journalRows, has_more: false });
      }
      if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...stored]);
      return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
    });
    mount(meta(["chat.journal"]));
    await settle(); await settle(); await settle();
    expect(callKeys()).toEqual([
      "GET /v1/chat/conversations/chat-12/items", "POST /v1/chat/conversations/chat-12/import",
      "GET /v1/chat/conversations/chat-12/items",
    ]);
    expect(state!.items.map((item) => item.id)).toEqual(["u1", "turn:t1:2"]); // still the backend's history
    expect(info).toHaveBeenCalledTimes(1);
    expect(String(info.mock.calls[0][0])).toContain("eşit");
    expect(String(info.mock.calls[0][0])).not.toContain("merhaba");
    info.mockRestore();
  });

  it("does nothing while the flag is off", async () => {
    mount(meta(["chat.journal"]));
    await settle(); await settle(); await settle();
    expect(itemsCalls()).toHaveLength(1); // only the import's head probe
  });

  it("does nothing without the capability, even with the flag on", async () => {
    enable();
    mount(meta(["chat.stream"]));
    await settle(); await settle(); await settle();
    expect(gatewayCalls()).toEqual([]);
  });

  it("never lets a shadow-read failure reach the chat", async () => {
    enable();
    const info = vi.spyOn(console, "info").mockImplementation(() => undefined);
    let reads = 0;
    mocks.apiJson.mockImplementation((service: string, method: string, path: string) => {
      if (service === "gateway") {
        if (method === "POST") return Promise.resolve({ ok: true, imported: true });
        reads += 1;
        return reads === 1 ? Promise.resolve({ ok: true, epoch: 1, rows: [], has_more: false })
          : Promise.reject(Object.assign(new Error("down"), { status: 503 }));
      }
      if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...stored]);
      return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
    });
    mount(meta(["chat.journal"]));
    await settle(); await settle(); await settle();
    expect(state!.items.map((item) => item.kind)).toEqual(["user", "text"]);
    expect(state!.loading).toBe(false);
    expect(String(info.mock.calls[0]?.[0])).toContain("başarısız");
    info.mockRestore();
  });
});

describe("journal read render (R2) from the chat session hook", () => {
  const enableRead = () => localStorage.setItem(JOURNAL_READ_FLAG, "1");
  const page = (rows: object[]) => ({ ok: true, epoch: 1, rows, has_more: false });
  // Kayıt yolunu zorlamak için done ve stopped kimlikleri defterin üretebileceğinden farklı.
  const full = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam"), { ...wire("turn:t1:9", "done", ""), text: null, cost_usd: 0.1 },
    wire("u2", "user", "dur"), { ...wire("rand-1", "stopped", "Durduruldu") }];
  const fullRows = [
    ...journalRows,
    { epoch: 1, seq: 3, kind: "terminal", turn_id: "t1", data: { reason: "done", cost_usd: 0.1 } },
    { epoch: 1, seq: 4, kind: "user_message", client_message_id: "u2", turn_id: "t2", data: { text: "dur" } },
    { epoch: 1, seq: 5, kind: "terminal", turn_id: "t2", data: { reason: "stopped" } },
  ];
  let backend: WireItem[];
  let gateway: (method: string, path: string) => Promise<unknown>;
  const patches: unknown[] = [];
  // Çizilen state sürümleri: tek reset beklenir (boş açılış hariç).
  const versions = new Set<unknown>();

  beforeEach(() => {
    backend = [...full];
    patches.length = 0;
    versions.clear();
    gateway = async (method) => (method === "POST" ? { ok: true, imported: true } : page(fullRows));
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, body?: unknown) => {
      if (service === "gateway") return gateway(method, path);
      if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...backend]);
      if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: backend, count: backend.length, last_id: backend.length });
      if (method === "PATCH") { patches.push(body); return Promise.resolve({ count: backend.length, last_id: backend.length }); }
      return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
    });
  });
  const track = () => { if (state && state.items.length > 0) versions.add(state.items); };
  const settleAll = async () => { for (let i = 0; i < 4; i++) { await settle(); track(); } };
  const wait = (ms: number) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });

  it("keeps today's behaviour with the flag off: backend history at once, no R2 decision", async () => {
    const info = vi.spyOn(console, "info").mockImplementation(() => undefined);
    mount(meta(["chat.journal"]));
    await settleAll();
    expect(state!.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
    expect(itemsCalls()).toHaveLength(1); // only the import's head probe
    expect(info.mock.calls.filter((call) => String(call[0]).startsWith("Defter okuması"))).toEqual([]);
    info.mockRestore();
  });

  it("draws an equal journal with one reset and the backend ids", async () => {
    enableRead();
    const info = vi.spyOn(console, "info").mockImplementation(() => undefined);
    mount(meta(["chat.journal"]));
    await settleAll();
    expect(state!.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
    expect(state!.loading).toBe(false);
    expect(versions.size).toBe(1);
    expect(info.mock.calls.map((call) => String(call[0]))).toEqual(["Defter okuması: journal (backend 5, defter 5)."]);
    info.mockRestore();
  });

  it("draws the backend history when the journal differs", async () => {
    enableRead();
    const info = vi.spyOn(console, "info").mockImplementation(() => undefined);
    gateway = async (method) => (method === "POST" ? { ok: true, imported: true } : page(fullRows.map((r) => (r.seq === 2
      ? { ...r, data: { type: "text", text: "selaz" } } : r))));
    mount(meta(["chat.journal"]));
    await settleAll();
    expect(state!.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
    expect(state!.loading).toBe(false);
    expect(String(info.mock.calls[0]?.[0])).toContain("different");
    info.mockRestore();
  });

  it("falls back to the backend when the gateway errors or hangs", async () => {
    enableRead();
    for (const failing of [() => Promise.reject(Object.assign(new Error("down"), { status: 503 })), () => new Promise<never>(() => undefined)]) {
      gateway = failing;
      mount(meta(["chat.journal"]));
      await settleAll(); await wait(120); await settleAll();
      expect(state!.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
      expect(state!.loading).toBe(false);
      await act(async () => root?.unmount());
      root = undefined; document.body.innerHTML = "";
      resetLegacyImportAttemptsForTests();
    }
  });

  it("draws nothing from a decision that finishes after the chat was switched", async () => {
    enableRead();
    let release: (value: unknown) => void = () => undefined;
    gateway = (method) => (method === "POST" ? Promise.resolve({ ok: true, imported: true })
      : new Promise((resolve) => { release = resolve; }));
    const container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    const render = (id: number | null) => act(() => root?.render(<GatewayMetaContext.Provider value={meta(["chat.journal"])}><Harness sessionId={id} /></GatewayMetaContext.Provider>));
    render(row.id);
    await settle();
    render(null); // sohbet değişti: eski karar hâlâ bekliyor
    await settle();
    await act(async () => release(page(fullRows)));
    await settleAll(); await wait(120);
    expect(state!.items).toEqual([]);
  });

  it("does not create duplicate done/stopped rows when saving after a journal render", async () => {
    enableRead();
    mount(meta(["chat.journal"]));
    await settleAll();
    expect(state!.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
    const messages = toWire(state!.items);
    await saveMessages({
      sessionId: row.id, messages, saved: savedTranscripts, isConflict: () => false,
      send: async (method, path, body) => (await mocks.apiJson("backend", method, path, body)),
    });
    expect(patches).toEqual([]); // backend taban çizgisiyle aynı: eklenecek öğe yok
    expect(messages.map((item) => item.id)).toEqual(backend.map((item) => item.id));
  });
});
