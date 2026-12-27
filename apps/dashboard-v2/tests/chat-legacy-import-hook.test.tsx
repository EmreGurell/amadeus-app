// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { resetLegacyImportAttemptsForTests } from "@/lib/chat-legacy-import";
import { GatewayMetaContext } from "@/lib/gateway-compat";
import type { GatewayMeta } from "@/lib/gateway-compat";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import type { WireItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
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

describe("legacy history import from the chat session hook", () => {
  it("imports the loaded history once the gateway offers chat.journal", async () => {
    mount(meta(["chat.stream", "chat.journal"]));
    await settle(); await settle();
    expect(callKeys()).toEqual(["GET /v1/chat/conversations/chat-12/items", "POST /v1/chat/conversations/chat-12/import"]);
    const body = gatewayCalls()[1][3] as { items: WireItem[]; source: string };
    expect(body.source).toBe("backend.chat_messages");
    expect(body.items.map((item) => item.id)).toEqual(["u1", "turn:t1:2"]);
    expect(state!.items).toHaveLength(2); // the chat itself loaded as always
  });

  it.each([["no meta", null], ["a gateway without the capability", meta(["chat.stream"])]])("does nothing with %s", async (_label, value) => {
    mount(value);
    await settle(); await settle();
    expect(gatewayCalls()).toEqual([]);
    expect(state!.items).toHaveLength(2);
  });

  it("never lets a gateway failure reach the chat", async () => {
    gatewayAnswers["GET /v1/chat/conversations/chat-12/items"] = Object.assign(new Error("down"), { status: 503 });
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    mount(meta(["chat.journal"]));
    await settle(); await settle();
    expect(state!.items.map((item) => item.kind)).toEqual(["user", "text"]);
    expect(state!.loading).toBe(false);
    expect(warn).toHaveBeenCalledTimes(1);
    expect(String(warn.mock.calls[0][0])).not.toContain("merhaba");
    warn.mockRestore();
  });

  it("tries a chat once per app session, however often it is opened", async () => {
    mount(meta(["chat.journal"]));
    await settle(); await settle();
    await act(async () => root?.unmount());
    root = undefined;
    mount(meta(["chat.journal"]));
    await settle(); await settle();
    expect(callKeys().filter((key) => key.startsWith("POST"))).toHaveLength(1);
  });

  it("does nothing for a new chat that has no stored history yet", async () => {
    mount(meta(["chat.journal"]), null);
    await settle();
    expect(gatewayCalls()).toEqual([]);
  });
});
