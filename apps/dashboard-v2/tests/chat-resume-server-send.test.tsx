// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { useUnattendedResumes, useUsageLimitResumeClock } from "@/hooks/use-usage-limit-resume";
import { brandTarget } from "@/components/app/model-picker";
import type { ChatSession, ApprovalMode } from "@/lib/api";
import { ensureServerOwnsResume, resetServerResumeCapabilityForTests } from "@/lib/chat-resume-server";
import { encodeSessionId, resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import { writeAutoResumeEnabled } from "@/lib/usage-limit";
import { listResumeIntents, reloadResumeIntents, runResumeClock, scheduleResume } from "@/lib/usage-limit-resume";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

const serverRow: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-remote", title: "Remote",
  created_at: "2026-12-01T10:00:00.000Z", parent_session_id: null,
};
const localRow: ChatSession = { ...serverRow, id: 7, cli_session_id: "cli-local" };
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
let root: Root | undefined;
let state: ReturnType<typeof useChatSession> | null;
let streams: { body: Record<string, unknown>; onLine: (line: string) => void; finish: () => void }[];
let capable: Set<string>;
let metaCalls: (string | undefined)[];

function Harness({ sessionId, sessions }: { sessionId: number; sessions: ChatSession[] }) {
  state = useChatSession({ approvalModeRef, sessionId, draftId: 1, env: "local", sessions, projects: [],
    onSessionCreated: vi.fn(), onSessionsChanged: vi.fn() });
  return null;
}
function mount(node: React.ReactNode) {
  const container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(node));
}
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

beforeEach(() => {
  localStorage.clear();
  reloadResumeIntents();
  resetSessionSlotsForTests();
  resetServerResumeCapabilityForTests();
  mocks.apiJson.mockReset(); mocks.apiStream.mockReset();
  streams = []; state = null; capable = new Set(); metaCalls = [];
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown, _t: unknown, _i: unknown, target?: string) => {
    if (path === "/v1/meta") {
      metaCalls.push(target);
      return Promise.resolve({ api_version: 1, min_client_api: 1, gateway_version: "x",
        capabilities: ["chat.stream", ...(target === undefined || capable.has(target) ? ["chat.resume"] : [])] });
    }
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [], count: 0, last_id: null });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { items: unknown[] };
      return Promise.resolve({ count: patch.items.length, last_id: patch.items.length || null });
    }
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_s: string, _m: string, _p: string, body: unknown, onLine: (line: string) => void) => {
    let finish!: () => void;
    const done = new Promise<void>((resolve) => { finish = resolve; });
    streams.push({ body: body as Record<string, unknown>, onLine, finish });
    return { done, cancel: vi.fn(async () => undefined) };
  });
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

async function sendOnce(row: ChatSession, options?: { input?: unknown }) {
  mount(<Harness sessionId={row.id} sessions={[row]} />);
  await settle();
  let sent!: Promise<unknown>;
  act(() => { sent = state!.send("Uzun iş", brandTarget("claude"), null, () => true, options); });
  await vi.waitFor(() => expect(streams).toHaveLength(1));
  const body = streams[0]!.body;
  await act(async () => { streams[0]!.onLine(JSON.stringify({ type: "done" })); streams[0]!.finish(); await sent; });
  return body;
}

describe("a server whose gateway owns the resume", () => {
  it("is told the preference with every turn: on", async () => {
    capable.add("srv");
    await ensureServerOwnsResume("srv");
    writeAutoResumeEnabled(true);
    expect(await sendOnce(shellSession("srv", serverRow))).toMatchObject({ auto_resume: true });
  });

  it("is told the preference with every turn: off", async () => {
    capable.add("srv");
    await ensureServerOwnsResume("srv");
    writeAutoResumeEnabled(false);
    expect(await sendOnce(shellSession("srv", serverRow))).toMatchObject({ auto_resume: false });
  });

  it("a resume the person sent asks for none (no chain)", async () => {
    capable.add("srv");
    await ensureServerOwnsResume("srv");
    writeAutoResumeEnabled(true);
    expect(await sendOnce(shellSession("srv", serverRow), { input: { auto_resume: "continue" } })).toMatchObject({ auto_resume: false });
  });

  it("the app makes no intent of its own and drops one left from before, unsent", async () => {
    const shell = encodeSessionId("srv", serverRow.id);
    const now = Date.now();
    scheduleResume({ chatKey: `session:${shell}`, limitId: "left", resetsAt: now + 60_000, source: "provider", kind: "continue" });
    // Its time has come (the app's clock marks it due) before the server answered.
    runResumeClock(now + 80_000);
    expect(listResumeIntents()[0]!.status).toBe("due");
    capable.add("srv");
    let unattended: unknown[] = [];
    function Clock() { useUsageLimitResumeClock(); unattended = useUnattendedResumes(); return null; }
    mount(<Clock />);
    await settle();
    await settle();
    expect(metaCalls).toEqual(["srv"]);
    expect(listResumeIntents()).toHaveLength(0);
    expect(unattended).toHaveLength(0);
    expect(streams).toHaveLength(0);
  });
});

describe("nothing changes elsewhere", () => {
  it("a server without the capability: no field, the app's own intents stay", async () => {
    await ensureServerOwnsResume("srv");
    const shell = encodeSessionId("srv", serverRow.id);
    scheduleResume({ chatKey: `session:${shell}`, limitId: "mine", resetsAt: Date.now() + 60_000, source: "provider", kind: "continue" });
    expect(await sendOnce(shellSession("srv", serverRow))).not.toHaveProperty("auto_resume");
    expect(listResumeIntents()).toHaveLength(1);
  });

  it("this Mac's gateway: never asked, no field, even when its meta would offer the capability", async () => {
    expect(await ensureServerOwnsResume("local")).toBe(false);
    const body = await sendOnce(localRow);
    expect(body).not.toHaveProperty("auto_resume");
    expect(metaCalls).toEqual([]);
    expect(mocks.apiJson.mock.calls.some((call) => String(call[2]).startsWith("/v1/chat/resumes"))).toBe(false);
  });
});

// Fix 1, item 2: while the server's answer is not known, the app's own due intent is not told about.
describe("while the server's meta is on its way", () => {
  function deferMeta() {
    let answer!: (value: unknown) => void;
    let fail!: (error: unknown) => void;
    const base = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service: string, method: string, path: string, ...rest: unknown[]) => {
      if (path === "/v1/meta") return new Promise((resolve, reject) => { answer = resolve; fail = reject; });
      return base(service, method, path, ...rest);
    });
    return { answer: (value: unknown) => answer(value), fail: (error: unknown) => fail(error) };
  }
  async function dueIntentWithClock() {
    const shell = encodeSessionId("srv", serverRow.id);
    const now = Date.now();
    scheduleResume({ chatKey: `session:${shell}`, limitId: "left", resetsAt: now + 60_000, source: "provider", kind: "continue" });
    runResumeClock(now + 80_000);
    let unattended: unknown[] = [];
    function Clock() { useUsageLimitResumeClock(); unattended = useUnattendedResumes(); return null; }
    mount(<Clock />);
    await settle();
    return () => unattended;
  }

  it("not listed until the answer; a valid no: listed as today", async () => {
    const meta = deferMeta();
    const unattended = await dueIntentWithClock();
    expect(listResumeIntents()[0]!.status).toBe("due");
    expect(unattended()).toHaveLength(0);
    await act(async () => { meta.answer({ api_version: 1, min_client_api: 1, gateway_version: "x", capabilities: ["chat.stream"] }); });
    await settle();
    expect(unattended()).toHaveLength(1);
  });

  it("not listed until the answer; yes: dropped, never listed", async () => {
    const meta = deferMeta();
    const unattended = await dueIntentWithClock();
    expect(unattended()).toHaveLength(0);
    await act(async () => { meta.answer({ api_version: 1, min_client_api: 1, gateway_version: "x", capabilities: ["chat.resume"] }); });
    await settle();
    expect(unattended()).toHaveLength(0);
    expect(listResumeIntents()).toHaveLength(0);
  });

  it("no answer at all (an error) from a server never heard say yes: today's behaviour", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    const meta = deferMeta();
    const unattended = await dueIntentWithClock();
    expect(unattended()).toHaveLength(0);
    await act(async () => { meta.fail(new Error("timeout")); });
    await settle();
    expect(unattended()).toHaveLength(1);
    warn.mockRestore();
  });
});
