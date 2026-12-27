// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatSession } from "@/hooks/use-chat-session";
import { brandTarget } from "@/components/app/model-picker";
import { ApiError, type ChatSession, type Project, type ApprovalMode } from "@/lib/api";
import type { WireItem } from "@/lib/transcript";
import { chatProjectDraftReducer, chatProjectIdForChat, chatProjectIdForDraft, projectIdForDraft, type ChatProjectDraft } from "@/lib/chat-project-draft";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream };
});

type HookState = ReturnType<typeof useChatSession>;
type PendingStream = {
  body: Record<string, unknown>;
  onLine: (line: string) => void;
  finish: () => void;
  fail: (error: Error) => void;
};

const createdSession: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null,
  fast: null, project_id: 41, adhoc_workdir: null, cli_session_id: "cli-12", title: "First prompt",
  created_at: "2026-10-07T10:00:00.000Z", parent_session_id: null, chat_project_id: 7,
};
const repoProject: Project = {
  id: 41, name: "Source", repo_path: "/workspace/source", vault_note: "", github_url: null, default_branch: "main",
};

let root: Root | undefined;
let container: HTMLDivElement;
let state: HookState | null;
let streams: PendingStream[];
const approvalModeRef: { current: ApprovalMode } = { current: "ask" };
const onSessionCreated = vi.fn();
const target = brandTarget("claude");

function Harness({ sessionId, draftId, chatProjectId, chatProjectDraft, sessions, projects = [] }: {
  sessionId: number | null; draftId: number; chatProjectId?: number;
  chatProjectDraft?: ChatProjectDraft | null; sessions: ChatSession[]; projects?: Project[];
}) {
  const draftProjectId = chatProjectIdForDraft(chatProjectDraft ?? null, draftId);
  state = useChatSession({ approvalModeRef, sessionId, draftId, chatProjectId: draftProjectId ?? chatProjectId, sessions, projects,
    onSessionCreated, onSessionsChanged: vi.fn() });
  return null;
}

function mount(element: React.ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(element));
}

async function settle() {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
}

// A new chat's first stream opens once its session reservation has been answered or refused.
async function beginSend(prompt: string, project: Project | null = null, skillIds: string[] = []): Promise<{ sent: Promise<unknown>; stream: PendingStream }> {
  if (!state) throw new Error("Chat session hook is not mounted");
  let sent!: Promise<unknown>;
  const opened = streams.length;
  act(() => { sent = state!.send(prompt, target, project, () => true, { skillIds }); });
  await act(async () => { await vi.waitFor(() => expect(streams.length).toBeGreaterThan(opened)).catch(() => undefined); });
  const stream = streams.at(-1);
  if (!stream) throw new Error("Chat stream was not created");
  return { sent, stream };
}

async function finishSend(sent: Promise<unknown>, stream: PendingStream) {
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "done", cli_session_id: "cli-12" }));
    stream.finish();
    await sent;
  });
}

async function sendAndFinish(prompt: string, project: Project | null = null, skillIds: string[] = []) {
  const { sent, stream } = await beginSend(prompt, project, skillIds);
  await finishSend(sent, stream);
}

beforeEach(() => {
  mocks.apiJson.mockReset();
  mocks.apiStream.mockReset();
  onSessionCreated.mockReset();
  streams = [];
  approvalModeRef.current = "ask";
  state = null;
  let messages: WireItem[] = [];
  let lastId: number | null = null;
  mocks.apiJson.mockImplementation((_service: string, method: string, path: string, body: unknown) => {
    if (method === "GET" && path.endsWith("/messages")) return Promise.resolve([...messages]);
    if (method === "GET" && path.endsWith("/messages/snapshot")) return Promise.resolve({ items: [...messages], count: messages.length, last_id: lastId });
    if (method === "PATCH" && path.endsWith("/messages")) {
      const patch = body as { from_seq: number; expected_count: number; expected_last_id: number | null; items: WireItem[] };
      if (patch.expected_count !== messages.length || patch.expected_last_id !== lastId) return Promise.reject(new ApiError(409, "conflict"));
      messages = [...messages.slice(0, patch.from_seq), ...patch.items];
      lastId = messages.length ? (lastId ?? 0) + 1 : null;
      return Promise.resolve({ count: messages.length, last_id: lastId });
    }
    if (method === "POST" && path.endsWith("/activity")) return Promise.resolve({ status: "ok" });
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve(createdSession);
    if (method === "PUT") return Promise.resolve(undefined);
    return Promise.reject(new Error(`Unexpected request: ${method} ${path}`));
  });
  mocks.apiStream.mockImplementation((_service: string, _method: string, _path: string, body: unknown,
    onLine: (line: string) => void) => {
    let finish!: () => void;
    let fail!: (error: Error) => void;
    const done = new Promise<void>((resolve, reject) => { finish = resolve; fail = reject; });
    streams.push({ body: body as Record<string, unknown>, onLine, finish, fail });
    return { done, cancel: vi.fn(async () => undefined) };
  });
  document.body.innerHTML = "";
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

it("records project activity once when a user turn is accepted, not while waiting or on later events", async () => {
  mount(<Harness chatProjectId={7} draftId={-7} sessionId={null} sessions={[]} />);
  await settle();
  const { sent, stream } = await beginSend("Start work");
  const activity = () => mocks.apiJson.mock.calls.filter((call) => call[2] === "/chat-projects/7/activity");
  await act(async () => stream.onLine(JSON.stringify({ type: "waiting_account" })));
  expect(activity()).toHaveLength(0);
  await act(async () => stream.onLine(JSON.stringify({ type: "text", delta: "started" })));
  expect(activity()).toHaveLength(1);
  await finishSend(sent, stream);
  expect(activity()).toHaveLength(1);
});

it("uses the linked repo path and id on the first project stream and later turns", async () => {
  mount(<Harness chatProjectId={7} draftId={-7} sessionId={null} sessions={[]} projects={[repoProject]} />);
  await settle();

  await sendAndFinish("First prompt", repoProject, ["skill-first"]);

  expect(streams[0].body).toMatchObject({ chat_project_id: 7, workdir: "/workspace/source", prompt: "First prompt", skill_ids: ["skill-first"] });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions",
    expect.objectContaining({ chat_project_id: 7, project_id: 41, title: "First prompt" }));
  expect(onSessionCreated).toHaveBeenCalledWith(createdSession);

  await act(async () => root?.render(<Harness chatProjectId={7} draftId={-7} sessionId={12} sessions={[createdSession]} projects={[repoProject]} />));
  await settle();
  const movedSession = { ...createdSession, chat_project_id: 9 };
  const movingTurn = await beginSend("During move", null, ["skill-follow-up"]);
  expect(movingTurn.stream.body).toMatchObject({ chat_project_id: 7, skill_ids: ["skill-follow-up"] });
  await act(async () => root?.render(<Harness chatProjectId={7} draftId={-7} sessionId={12} sessions={[movedSession]} projects={[repoProject]} />));
  await finishSend(movingTurn.sent, movingTurn.stream);

  const removedSession = { ...createdSession, chat_project_id: null };
  const removingTurn = await beginSend("During removal");
  expect(removingTurn.stream.body).toMatchObject({ chat_project_id: 9 });
  await act(async () => root?.render(<Harness chatProjectId={7} draftId={-7} sessionId={12} sessions={[removedSession]} projects={[repoProject]} />));
  await finishSend(removingTurn.sent, removingTurn.stream);

  await sendAndFinish("After removal");
  expect(streams[3].body).not.toHaveProperty("chat_project_id");
});

it("surfaces three message conflicts as a persistence error without an unconditional replace", async () => {
  const row = { ...createdSession, id: 212 };
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "PATCH" && path === "/chat/sessions/212/messages") return Promise.reject(new ApiError(409, "conflict"));
    return original(service, method, path, body);
  });
  mount(<Harness draftId={1} sessionId={212} sessions={[row]} projects={[repoProject]} />);
  await settle();
  const { sent, stream } = await beginSend("Persist this answer");
  await act(async () => stream.onLine(JSON.stringify({ type: "text", delta: "answer" })));
  await finishSend(sent, stream);

  expect(await sent).toEqual({ ok: false, persistenceFailed: true });
  expect(state!.persistError).toContain("3 denemede kaydedilemedi");
  expect(state!.items.some((item) => item.text === "answer")).toBe(true);
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "PATCH" && call[2] === "/chat/sessions/212/messages")).toHaveLength(3);
  expect(mocks.apiJson.mock.calls.some((call) => call[1] === "PUT")).toBe(false);
});

it("remembers loaded tool items as the baseline before saving a later tool result", async () => {
  const row = { ...createdSession, id: 213 };
  const tool: WireItem = {
    id: "reopened-tool", kind: "tool", text: null, tool: "read_file", input: null,
    output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null,
  };
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "GET" && path === "/chat/sessions/213/messages") return Promise.resolve([tool]);
    if (method === "GET" && path === "/chat/sessions/213/messages/snapshot") {
      return Promise.resolve({ items: [tool], count: 1, last_id: 101 });
    }
    if (method === "PATCH" && path === "/chat/sessions/213/messages") {
      const patch = body as { from_seq: number; items: WireItem[] };
      return Promise.resolve({ count: patch.from_seq + patch.items.length, last_id: 102 });
    }
    return original(service, method, path, body);
  });
  mount(<Harness draftId={1} sessionId={213} sessions={[row]} projects={[repoProject]} />);
  await settle();
  const { sent, stream } = await beginSend("Finish the tool");
  await act(async () => stream.onLine(JSON.stringify({ type: "tool_result", tool: "read_file", output: "loaded result" })));
  await finishSend(sent, stream);

  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/213/messages",
    expect.objectContaining({ from_seq: 0, expected_count: 1, expected_last_id: 101,
      items: expect.arrayContaining([expect.objectContaining({ id: "reopened-tool", output: "loaded result" })]) }));
  expect(state!.persistError).toBeNull();
});

it("keeps the project id for a draft after its handoff is consumed and a first stream fails", async () => {
  let projectDraft = chatProjectDraftReducer(null, {
    type: "handoffAccepted", draftId: -7, chatProjectId: 7, projectId: 41,
  });
  mount(<Harness chatProjectDraft={projectDraft} draftId={-7} sessionId={null} sessions={[]} />);
  await settle();

  const firstAttempt = await beginSend("Retry this prompt");
  expect(firstAttempt.stream.body).toMatchObject({ chat_project_id: 7 });
  await act(async () => {
    firstAttempt.stream.onLine(JSON.stringify({ type: "error", message: "Stream failed" }));
    firstAttempt.stream.fail(new Error("Stream failed"));
    await firstAttempt.sent;
  });

  projectDraft = chatProjectDraftReducer(projectDraft, { type: "submissionConsumed", draftId: -7 });
  expect(projectIdForDraft(projectDraft, -7)).toBe(41);
  await act(async () => root?.render(<Harness chatProjectDraft={projectDraft} draftId={-7} sessionId={null} sessions={[]} />));
  await settle();
  await sendAndFinish("Retry this prompt");

  expect(streams[1].body).toMatchObject({ chat_project_id: 7 });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions",
    expect.objectContaining({ chat_project_id: 7 }));
});

it("clears a project draft when its session is created or the user changes chats", () => {
  const draft = chatProjectDraftReducer(null, { type: "handoffAccepted", draftId: -7, chatProjectId: 7, projectId: 41 });

  expect(projectIdForDraft(draft, -7)).toBe(41);
  const changedProject = chatProjectDraftReducer(draft, { type: "projectChanged", draftId: -7, chatProjectId: 9 });
  expect(chatProjectIdForDraft(changedProject, -7)).toBe(9);
  expect(projectIdForDraft(changedProject, -7)).toBe(41);
  expect(chatProjectDraftReducer(draft, { type: "sessionCreated", draftId: -7 })).toBeNull();
  expect(chatProjectDraftReducer(draft, {
    type: "routeChanged", route: { page: "chat", sessionId: 12 },
  })).toBeNull();
  expect(chatProjectDraftReducer(draft, {
    type: "routeChanged", route: { page: "chat", sessionId: null, draftId: 8 },
  })).toBeNull();
  expect(chatProjectIdForDraft(draft, 8)).toBeUndefined();
});

it("creates a new draft without carrying a previous project's chat_project_id", async () => {
  mount(<Harness chatProjectId={undefined} draftId={8} sessionId={null} sessions={[]} />);
  await settle();

  await sendAndFinish("New chat prompt");

  expect(streams[0].body).not.toHaveProperty("chat_project_id");
  const savedSession = mocks.apiJson.mock.calls.find((call) => call[1] === "POST" && call[2] === "/chat/sessions")?.[3];
  expect(savedSession).not.toHaveProperty("chat_project_id");
});

it("uses the session row project for chat menus and keeps draft project selection", () => {
  expect(chatProjectIdForChat(12, [createdSession], 9)).toBe(7);
  expect(chatProjectIdForChat(null, [], 9)).toBe(9);
  expect(chatProjectIdForChat(99, [createdSession], 9)).toBeNull();
});

it("sends and persists a new conversation mode, using a mid-turn change on the next turn", async () => {
  approvalModeRef.current = "auto_risky";
  mount(<Harness draftId={1} sessionId={null} sessions={[]} />);
  await settle();
  const first = await beginSend("First approval prompt");
  expect(first.stream.body.approval_mode).toBe("auto_risky");
  approvalModeRef.current = "full_auto";
  expect(first.stream.body.approval_mode).toBe("auto_risky");
  await finishSend(first.sent, first.stream);
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions", expect.objectContaining({ approval_mode: "full_auto" }));
  await act(async () => root?.render(<Harness draftId={1} sessionId={12} sessions={[{ ...createdSession, approval_mode: "full_auto" }]} projects={[repoProject]} />));
  await settle();
  approvalModeRef.current = "ask";
  await sendAndFinish("Next approval prompt");
  expect(streams.at(-1)!.body.approval_mode).toBe("ask");
});

it.each([false, true])("preserves the first session when its mode changes during POST (PATCH failure: %s)", async (patchFails) => {
  if (patchFails) vi.spyOn(console, "warn").mockImplementation(() => {});
  mount(<Harness draftId={1} sessionId={null} sessions={[]} />);
  await settle();
  let release!: (row: ChatSession) => void;
  const post = new Promise<ChatSession>((resolve) => { release = resolve; });
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "POST" && path === "/chat/sessions") return post;
    if (method === "PATCH" && path === "/chat/sessions/12") return patchFails
      ? Promise.reject(new Error("unavailable")) : Promise.resolve({ ...createdSession, approval_mode: body.approval_mode });
    return original(service, method, path, body);
  });
  const first = await beginSend("Create race");
  await act(async () => {
    first.stream.onLine(JSON.stringify({ type: "done", cli_session_id: "cli-12" }));
    first.stream.finish();
    await Promise.resolve(); await Promise.resolve();
  });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions", expect.objectContaining({ approval_mode: "ask" }));
  approvalModeRef.current = "full_auto";
  await act(async () => { release({ ...createdSession, approval_mode: "ask" }); await first.sent; });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "PATCH", "/chat/sessions/12", { approval_mode: "full_auto" });
  expect(onSessionCreated).toHaveBeenCalledWith(expect.objectContaining({ approval_mode: patchFails ? "ask" : "full_auto" }));
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "POST" && call[2] === "/chat/sessions")).toHaveLength(1);
  if (patchFails) {
    expect(state!.persistError).toContain("Onay modu kaydedilemedi");
    vi.restoreAllMocks();
  }
});

it("uses the gateway session identity from stream events and isolates another chat", async () => {
  mount(<Harness draftId={1} sessionId={12} sessions={[createdSession]} projects={[repoProject]} />);
  await settle();
  const turn = await beginSend("Live identity");
  expect(state!.gatewaySessionId).toBeNull();
  expect(turn.stream.body.session_id).not.toBe("chat-live-12");
  await act(async () => turn.stream.onLine(JSON.stringify({
    type: "approval_request", approval_id: "ap-live", session_id: "chat-live-12", tool: "write_file",
  })));
  expect(state!.gatewaySessionId).toBe("chat-live-12");
  expect(state!.items.find((item) => item.approvalId === "ap-live")?.decision).toBeUndefined();
  await act(async () => turn.stream.onLine(JSON.stringify({
    type: "approval.decided", approval_id: "ap-live", decision: "auto", session_id: "chat-live-12",
  })));
  expect(state!.items.find((item) => item.approvalId === "ap-live")?.decision).toBe("auto");
  await finishSend(turn.sent, turn.stream);
  await act(async () => root?.render(<Harness draftId={2} sessionId={null} sessions={[createdSession]} projects={[repoProject]} />));
  expect(state!.gatewaySessionId).toBeNull();
});


it("persists the early provider session after a timed-out first turn and resumes it", async () => {
  mount(<Harness draftId={8103} sessionId={null} sessions={[]} />);
  await settle();
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve({ ...createdSession,
      cli_session_id: (body as { cli_session_id: string }).cli_session_id });
    return original(service, method, path, body);
  });
  const { sent, stream } = await beginSend("First timeout");
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "session", cli_session_id: "early-provider-id", session_id: "early-gateway-id" }));
    stream.onLine(JSON.stringify({ type: "text", delta: "partial work" }));
    stream.onLine(JSON.stringify({ type: "error", message: "tur zaman aşımına uğradı: hareketsizlik süresi" }));
    stream.finish();
    expect(await sent).toEqual({ ok: false });
  });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions",
    expect.objectContaining({ cli_session_id: "early-provider-id" }));
  expect(state!.items).toContainEqual(expect.objectContaining({ kind: "user", text: "First timeout" }));
  expect(state!.items.filter((item) => item.kind === "error")).toHaveLength(1);
  expect(state!.gatewaySessionId).toBe("early-gateway-id");
  const continuation = await beginSend("devam et");
  expect(continuation.stream.body.cli_session_id).toBe("early-provider-id");
  await act(async () => {
    continuation.stream.onLine(JSON.stringify({ type: "done", cli_session_id: "early-provider-id" }));
    continuation.stream.finish();
    await continuation.sent;
  });
});

it("saves a first draft turn that completes after unmount without selecting it elsewhere", async () => {
  mount(<Harness draftId={8104} sessionId={null} sessions={[]} />);
  await settle();
  const original = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation((service, method, path, body) => {
    if (method === "POST" && path === "/chat/sessions") return Promise.resolve({ ...createdSession, id: 8104 });
    return original(service, method, path, body);
  });
  const { sent, stream } = await beginSend("Background draft");
  await act(async () => root!.unmount());
  root = undefined;
  await act(async () => {
    stream.onLine(JSON.stringify({ type: "session", cli_session_id: "cli-12" }));
    stream.onLine(JSON.stringify({ type: "text", delta: "draft finished" }));
    stream.onLine(JSON.stringify({ type: "done", cli_session_id: "cli-12" }));
    stream.finish();
    expect(await sent).toEqual({ ok: true });
  });
  expect(mocks.apiJson).toHaveBeenCalledWith("backend", "POST", "/chat/sessions",
    expect.objectContaining({ title: "Background draft" }));
  expect(mocks.apiJson.mock.calls.filter((call) => call[1] === "PATCH" && call[2].endsWith("/messages")))
    .toHaveLength(1);
  expect(onSessionCreated).not.toHaveBeenCalled();
});
