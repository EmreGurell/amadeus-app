// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useChatGoal } from "@/hooks/use-chat-goal";
import { CHAT_GOAL_OLD_GATEWAY_RETRY_MS, publishChatGoalEvent, resetGoalDismissMemory, resetGoalEndpointMemory,
  setGoalEndpointClock } from "@/lib/chat-goal";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let state: ReturnType<typeof useChatGoal>;
const onGoalTurn = vi.fn();

const goalView = (extra: Record<string, unknown> = {}) => ({
  id: "goal_1", objective: "Göçü bitir", success_criteria: ["testler geçiyor"], status: "active", source: "model",
  turns_used: 3, max_turns: 20, tokens_used: 1000, token_budget: null, empty_turns: 0, elapsed_seconds: 5,
  last_note: "", last_evidence: [], closed_reason: "", ...extra,
});
const body = (goal: unknown = goalView(), extra: Record<string, unknown> = {}) => ({
  session_id: "chat-7", goal, limits: { default_max_turns: 20, max_turns_ceiling: 50, token_budget_ceiling: null },
  continuing: false, continue_turn_id: "", ...extra,
});
const failure = (status: number, error = "x") => Object.assign(new Error(error), { status, body: JSON.stringify({ error }) });
// What the gateway's router answers for a route it does not have (not the gateway's own {"error": ...}).
const routerMissing = (status = 404) => Object.assign(new Error("404 page not found"), { status, body: "404 page not found\n" });
const goalReads = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "GET" && String(call[2]).startsWith("/v1/chat/goal"));
const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST");
async function flush() { await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); }); }
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((done, fail) => { resolve = done; reject = fail; });
  return { promise, resolve, reject };
}

function Harness({ scope = "session:7", sessionId = 7, gatewaySessionId = "chat-7", cliSessionId = null, turnActive = false,
  watchDelaysMs = [0, 0] }: {
  scope?: string; sessionId?: number | null; gatewaySessionId?: string | null; cliSessionId?: string | null;
  turnActive?: boolean; watchDelaysMs?: readonly number[];
}) {
  state = useChatGoal({ scope, sessionId, gatewaySessionId, cliSessionId, turnActive, onGoalTurn, watchDelaysMs });
  return null;
}
const render = async (props: Parameters<typeof Harness>[0] = {}) => { await act(async () => root.render(<Harness {...props} />)); };

beforeEach(() => {
  localStorage.clear();
  resetGoalEndpointMemory();
  resetGoalDismissMemory();
  setGoalEndpointClock();
  onGoalTurn.mockReset();
  mocks.apiJson.mockReset().mockResolvedValue(body());
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; setGoalEndpointClock(); });

it("reads the chat's goal when it opens, by its gateway session, else by its provider session", async () => {
  await render();
  await flush();
  expect(goalReads().map((call) => call[2])).toEqual(["/v1/chat/goal?session_id=chat-7"]);
  expect(state.goal?.objective).toBe("Göçü bitir");
  expect(state.visible).toBe(true);
  await act(async () => root.unmount());
  root = createRoot(container);
  await render({ scope: "session:8", sessionId: 8, gatewaySessionId: null, cliSessionId: "chat-8" });
  await flush();
  expect(goalReads().at(-1)?.[2]).toBe("/v1/chat/goal?cli_session_id=chat-8");
});

it("reads nothing for a draft or a chat with no gateway identity, and shows no card", async () => {
  await render({ scope: "draft:1", sessionId: null, gatewaySessionId: null });
  await render({ scope: "session:9", sessionId: 9, gatewaySessionId: null, cliSessionId: null });
  await flush();
  expect(goalReads()).toHaveLength(0);
  expect(state.visible).toBe(false);
});

it("shows no card when the gateway answers no goal (a bridge chat, or none yet)", async () => {
  mocks.apiJson.mockResolvedValue(body(null));
  await render();
  await flush();
  expect(state.goal).toBeNull();
  expect(state.visible).toBe(false);
});

it("follows the chat's goal events, and only its own", async () => {
  await render();
  await flush();
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-other", goal_change: "paused", goal: goalView({ status: "paused" }) }));
  expect(state.goal?.status).toBe("active");
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "limited",
    goal: goalView({ status: "budget_limited", turns_used: 20 }) }));
  expect(state.goal).toMatchObject({ status: "budget_limited", turnsUsed: 20 });
  // A change this client does not know: the goal in the event is what counts.
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "someday", goal: goalView({ status: "paused" }) }));
  expect(state.goal?.status).toBe("paused");
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "cleared", goal: null }));
  expect(state.visible).toBe(false);
});

it("takes a goal the first turn created, when the chat had no answer yet", async () => {
  mocks.apiJson.mockRejectedValue(failure(500));
  vi.spyOn(console, "warn").mockImplementation(() => {});
  await render();
  await flush();
  expect(state.goal).toBeNull();
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "created", goal: goalView() }));
  expect(state.goal?.id).toBe("goal_1");
  expect(state.error).toBeNull();
});

it("drops the answer of a chat it has left", async () => {
  const slow = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(slow.promise).mockResolvedValue(body(null, { session_id: "chat-8" }));
  await render();
  await render({ scope: "session:8", sessionId: 8, gatewaySessionId: "chat-8" });
  await flush();
  await act(async () => { slow.resolve(body()); });
  await flush();
  expect(state.goal).toBeNull();
  expect(state.visible).toBe(false);
});

it("keeps the goal an event brought while its read was out", async () => {
  const slow = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(slow.promise);
  await render();
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "paused", goal: goalView({ status: "paused" }) }));
  await act(async () => { slow.resolve(body(goalView({ status: "active" }), { continuing: true })); });
  await flush();
  expect(state.goal?.status).toBe("paused");
});

it("shows nothing on a gateway without goals and does not ask it again for five minutes", async () => {
  let now = 0;
  setGoalEndpointClock(() => now);
  mocks.apiJson.mockRejectedValue(routerMissing());
  const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
  await render();
  await flush();
  expect(state.visible).toBe(false);
  expect(state.error).toBeNull();
  expect(warn).not.toHaveBeenCalled();
  await render({ scope: "session:8", sessionId: 8, gatewaySessionId: "chat-8" });
  await flush();
  expect(goalReads()).toHaveLength(1);
  now += CHAT_GOAL_OLD_GATEWAY_RETRY_MS;
  mocks.apiJson.mockResolvedValue(body());
  await render({ scope: "session:7", sessionId: 7, gatewaySessionId: "chat-7" });
  await flush();
  expect(goalReads()).toHaveLength(2);
  expect(state.visible).toBe(true);
});

it("does nothing with a read that comes back after the chat was closed", async () => {
  const slow = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(slow.promise);
  await render({ watchDelaysMs: [0, 0] });
  await act(async () => root.unmount());
  root = createRoot(container);
  await act(async () => { slow.resolve(body(goalView(), { continuing: true, continue_turn_id: "turn-3" })); });
  for (let i = 0; i < 4; i += 1) await flush();
  // No goal turn handed over, no search timer, so no second read.
  expect(onGoalTurn).not.toHaveBeenCalled();
  expect(goalReads()).toHaveLength(1);
});

it("does not leave a chat's buttons off when it is left and come back to while an action is out", async () => {
  await render();
  await flush();
  const answer = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(answer.promise);
  act(() => { void state.pause(); });
  expect(state.busy).toBe(true);
  // A draft: it reads nothing, so nothing of its own replaces the first chat's state.
  await render({ scope: "draft:1", sessionId: null, gatewaySessionId: null });
  await flush();
  expect(state.busy).toBe(false);
  await render();
  await flush();
  expect(state.busy).toBe(false);
  expect(state.goal?.status).toBe("active");
  // The old chat's answer is not this visit's: it neither shows nor blocks.
  await act(async () => { answer.resolve(body(goalView({ status: "paused" }))); });
  await flush();
  expect(state.busy).toBe(false);
  mocks.apiJson.mockResolvedValueOnce(body(goalView({ status: "paused" })));
  await act(async () => { await state.pause(); });
  expect(posts()).toHaveLength(2);
});

it("takes away the goal when a later read says the gateway has none, unless an event came meanwhile", async () => {
  await render({ turnActive: true });
  await flush();
  expect(state.visible).toBe(true);
  mocks.apiJson.mockRejectedValueOnce(routerMissing());
  await render({ turnActive: false });
  await flush();
  expect(state.goal).toBeNull();
  expect(state.visible).toBe(false);

  resetGoalEndpointMemory();
  mocks.apiJson.mockResolvedValueOnce(body());
  await render({ turnActive: true, scope: "session:9", sessionId: 9, gatewaySessionId: "chat-9" });
  await flush();
  expect(state.visible).toBe(true);
  const slow = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(slow.promise);
  await render({ turnActive: false, scope: "session:9", sessionId: 9, gatewaySessionId: "chat-9" });
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "paused", goal: goalView({ status: "paused" }) }));
  await act(async () => { slow.reject(routerMissing()); });
  await flush();
  expect(state.goal?.status).toBe("paused");
});

it("updates from the endpoint's answer, not before it", async () => {
  await render();
  await flush();
  const answer = deferred<unknown>();
  mocks.apiJson.mockReturnValueOnce(answer.promise);
  let done!: Promise<void>;
  act(() => { done = state.pause(); });
  expect(state.busy).toBe(true);
  expect(state.goal?.status).toBe("active");
  await act(async () => { answer.resolve(body(goalView({ status: "paused" }))); await done; });
  expect(posts()[0]).toEqual(["gateway", "POST", "/v1/chat/goal", { session_id: "chat-7", action: "pause" }]);
  expect(state.goal?.status).toBe("paused");
  expect(state.busy).toBe(false);
});

it("shows the endpoint's error and leaves the goal as it was", async () => {
  mocks.apiJson.mockResolvedValueOnce(body(goalView({ status: "budget_limited" })));
  await render();
  await flush();
  mocks.apiJson.mockRejectedValueOnce(failure(409, "önce bütçeyi artır"));
  await act(async () => { await state.resume(); });
  expect(state.error).toBe("önce bütçeyi artır");
  expect(state.goal?.status).toBe("budget_limited");
  mocks.apiJson.mockRejectedValueOnce(failure(400, "tur sınırı en çok 50"));
  await act(async () => { await state.raise({ maxTurns: 60 }); });
  expect(posts()[1][3]).toEqual({ session_id: "chat-7", max_turns: 60 });
  expect(state.error).toBe("tur sınırı en çok 50");
  mocks.apiJson.mockResolvedValueOnce(body(goalView({ max_turns: 30 })));
  await act(async () => { await state.raise({ maxTurns: 30 }); });
  expect(state.error).toBeNull();
  expect(state.goal).toMatchObject({ status: "active", maxTurns: 30 });
});

it("clears by the endpoint; the card goes with the goal", async () => {
  await render();
  await flush();
  mocks.apiJson.mockResolvedValueOnce(body(null));
  await act(async () => { await state.clear(); });
  expect(posts()[0][3]).toEqual({ session_id: "chat-7", action: "clear" });
  expect(state.visible).toBe(false);
});

// The goal event of a turn's end can come after its done: the stream is read to its end, and the goal is read once
// more when the turn has ended, so a change the stream did not bring is still shown.
it("reads the goal once more when a turn ends", async () => {
  await render({ turnActive: true });
  await flush();
  expect(goalReads()).toHaveLength(1);
  await render({ turnActive: true });
  await flush();
  expect(goalReads()).toHaveLength(1);
  mocks.apiJson.mockResolvedValue(body(goalView({ status: "budget_limited", turns_used: 20 })));
  await render({ turnActive: false });
  await flush();
  expect(goalReads()).toHaveLength(2);
  expect(state.goal?.status).toBe("budget_limited");
});

// A goal turn the gateway starts by itself, a second after the last turn ended: the chat is told of the new goal turn
// (the chat screen then joins it through the turn recovery), as soon as the gateway names it.
it("finds the goal turn the gateway starts after a turn, hands it over, and stops once the chat is in it", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "turn-1" }));
  await render({ turnActive: true });
  await flush();
  expect(onGoalTurn).not.toHaveBeenCalled();
  mocks.apiJson.mockReset()
    .mockResolvedValueOnce(body(goalView(), { continuing: true, continue_turn_id: "turn-1" }))
    .mockResolvedValue(body(goalView({ turns_used: 4 }), { continuing: true, continue_turn_id: "turn-2" }));
  // The chat joins the turn it is handed (its turn runs).
  onGoalTurn.mockImplementation(() => { void render({ turnActive: true, watchDelaysMs: [0, 0, 0] }); });
  await render({ turnActive: false, watchDelaysMs: [0, 0, 0] });
  for (let i = 0; i < 4; i += 1) await flush();
  // turn-1 is the turn the chat was in; the one the gateway started after it is handed over, once: the search stopped.
  expect(onGoalTurn.mock.calls.map((call) => call[0])).toEqual(["turn-2"]);
  expect(state.goal?.turnsUsed).toBe(4);
  // Since the reset: the read at the turn's end and one after the first delay.
  expect(goalReads()).toHaveLength(2);
});

it("hands the goal turn over again while the chat has not joined it, until its last delay", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "turn-1" }));
  await render({ turnActive: true });
  await flush();
  mocks.apiJson.mockReset()
    .mockResolvedValueOnce(body(goalView(), { continuing: true, continue_turn_id: "turn-1" }))
    .mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "turn-2" }));
  await render({ turnActive: false, watchDelaysMs: [0, 0] });
  for (let i = 0; i < 6; i += 1) await flush();
  // Read at the turn's end (turn-1), then after each delay (turn-2 both times).
  expect(goalReads()).toHaveLength(3);
  expect(onGoalTurn.mock.calls.map((call) => call[0])).toEqual(["turn-2", "turn-2"]);
});

it("hands over a goal turn already running when the chat opens", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "turn-5" }));
  await render({ watchDelaysMs: [] });
  await flush();
  expect(onGoalTurn.mock.calls.map((call) => call[0])).toEqual(["turn-5"]);
});

it("does not look for a goal turn while the goal is not carried on, or while a turn runs", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView({ status: "paused" }), { continuing: false, continue_turn_id: "" }));
  await render();
  await flush();
  await flush();
  expect(goalReads()).toHaveLength(1);
  expect(onGoalTurn).not.toHaveBeenCalled();
  mocks.apiJson.mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "turn-9" }));
  await render({ scope: "session:8", sessionId: 8, gatewaySessionId: "chat-8", turnActive: true });
  await flush();
  await flush();
  expect(goalReads()).toHaveLength(2);
  expect(onGoalTurn).not.toHaveBeenCalled();
});

it("stops looking after its last delay", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView(), { continuing: true, continue_turn_id: "" }));
  await render({ watchDelaysMs: [0, 0] });
  for (let i = 0; i < 6; i += 1) await flush();
  expect(goalReads()).toHaveLength(3);
  expect(onGoalTurn).not.toHaveBeenCalled();
});

it("closes a finished goal's card for the chat until a new goal comes", async () => {
  mocks.apiJson.mockResolvedValue(body(goalView({ status: "complete", last_evidence: ["go test ./... geçti"] })));
  await render();
  await flush();
  expect(state.visible).toBe(true);
  act(() => state.dismiss());
  expect(state.visible).toBe(false);
  await act(async () => root.unmount());
  root = createRoot(container);
  await render();
  await flush();
  expect(state.visible).toBe(false);
  act(() => publishChatGoalEvent({ type: "goal", session_id: "chat-7", goal_change: "created", goal: goalView({ id: "goal_2" }) }));
  expect(state.visible).toBe(true);
});
