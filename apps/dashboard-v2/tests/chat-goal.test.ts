import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

import {
  CHAT_GOAL_OLD_GATEWAY_RETRY_MS, applyGoalEvent, dismissGoal, dismissedGoalOf, formatGoalTokens, goalActions, goalBadge,
  goalBudgetText, goalErrorText, goalProgress, parseChatGoalResponse, postChatGoalAction, postChatGoalBudget,
  publishChatGoalEvent, readChatGoal, resetGoalDismissMemory, resetGoalEndpointMemory, setGoalEndpointClock,
  subscribeChatGoalEvents, type ChatGoalState,
} from "@/lib/chat-goal";

const goalView = (extra: Record<string, unknown> = {}) => ({
  id: "goal_1", objective: "Göçü bitir", success_criteria: ["testler geçiyor"], status: "active", source: "model",
  turns_used: 3, max_turns: 20, remaining_turns: 17, tokens_used: 12400, token_budget: 50000, remaining_tokens: 37600,
  empty_turns: 0, elapsed_seconds: 42, last_note: "", last_evidence: [], closed_reason: "",
  created_at: "2026-12-09T10:00:00Z", updated_at: "2026-12-09T10:00:00Z", started_at: "2026-12-09T10:00:00Z", ...extra,
});
const body = (goal: unknown = goalView(), extra: Record<string, unknown> = {}) => ({
  session_id: "chat-7", goal, limits: { default_max_turns: 20, max_turns_ceiling: 50, token_budget_ceiling: null },
  continuing: true, continue_turn_id: "", ...extra,
});
const parsed = (raw: unknown = body()) => parseChatGoalResponse(raw)!;
const goalOf = (extra: Record<string, unknown> = {}) => parsed(body(goalView(extra))).goal!;
const missing = (status: number, text = "not found") => Object.assign(new Error(text), { status, body: text });

beforeEach(() => {
  mocks.apiJson.mockReset();
  resetGoalEndpointMemory();
  setGoalEndpointClock();
  resetGoalDismissMemory();
  localStorage.clear();
});
afterEach(() => setGoalEndpointClock());

describe("parseChatGoalResponse", () => {
  it("reads the goal, the limits and the loop's fields", () => {
    const state = parsed();
    expect(state.sessionId).toBe("chat-7");
    expect(state.continuing).toBe(true);
    expect(state.continueTurnId).toBe("");
    expect(state.limits).toEqual({ defaultMaxTurns: 20, maxTurnsCeiling: 50, tokenBudgetCeiling: null });
    expect(state.goal).toMatchObject({ id: "goal_1", objective: "Göçü bitir", successCriteria: ["testler geçiyor"],
      status: "active", turnsUsed: 3, maxTurns: 20, tokensUsed: 12400, tokenBudget: 50000, lastEvidence: [] });
  });

  it("gives no goal for null and for a goal it cannot read, and null for a body with no goal field", () => {
    expect(parsed(body(null)).goal).toBeNull();
    expect(parsed(body({ id: "goal_1" })).goal).toBeNull();
    expect(parseChatGoalResponse({ session_id: "chat-7" })).toBeNull();
    expect(parseChatGoalResponse(null)).toBeNull();
    expect(parseChatGoalResponse([])).toBeNull();
  });

  it("drops a cleared goal and reads missing loop fields as not continuing", () => {
    expect(parsed(body(goalView({ status: "cleared" }))).goal).toBeNull();
    const old = parsed({ session_id: "chat-7", goal: goalView(), limits: { max_turns_ceiling: 50 } });
    expect(old.continuing).toBe(false);
    expect(old.continueTurnId).toBe("");
    expect(old.limits?.tokenBudgetCeiling).toBeNull();
  });
});

describe("goalBadge", () => {
  it.each([
    [{ status: "active" }, true, "Sürüyor"],
    [{ status: "active" }, false, "Bekliyor"],
    [{ status: "paused" }, true, "Duraklatıldı"],
    [{ status: "blocked" }, false, "Engellendi"],
    [{ status: "budget_limited" }, false, "Bütçe doldu"],
    [{ status: "usage_limited" }, false, "Kullanım limiti"],
    [{ status: "complete" }, false, "Tamamlandı"],
  ])("%o (continuing %s) reads %s", (extra, continuing, label) => {
    expect(goalBadge(goalOf(extra), continuing).label).toBe(label);
  });

  it("shows an unknown status as it is", () => {
    expect(goalBadge(goalOf({ status: "someday" }), false).label).toBe("someday");
  });
});

describe("goalActions", () => {
  const actions = (status: string) => {
    const a = goalActions(goalOf({ status }));
    return Object.entries(a).filter(([, on]) => on).map(([name]) => name).sort();
  };
  it.each([
    // The gateway's person transitions (room.GoalTransitionAllowed) and its budget endpoint (any unfinished goal).
    ["active", ["clear", "pause", "raise"]],
    ["paused", ["clear", "raise", "resume"]],
    ["blocked", ["clear", "pause", "raise", "resume"]],
    ["usage_limited", ["clear", "raise", "resume"]],
    ["budget_limited", ["clear", "raise"]],
    ["complete", ["dismiss"]],
    ["from-a-newer-gateway", ["clear"]],
  ])("%s offers %o", (status, expected) => {
    expect(actions(status)).toEqual(expected);
  });
});

describe("budget", () => {
  it.each([
    [0, "0"], [999, "999"], [1000, "1 bin"], [12400, "12,4 bin"], [50000, "50 bin"], [999_949, "999,9 bin"],
    [999_950, "1 milyon"], [1_250_000, "1,3 milyon"],
  ])("formats %d tokens as %s", (value, text) => {
    expect(formatGoalTokens(value)).toBe(text);
  });

  it("reads turns, and tokens against a budget or alone", () => {
    expect(goalBudgetText(goalOf())).toEqual({ turns: "Tur 3/20", tokens: "12,4 bin / 50 bin token" });
    expect(goalBudgetText(goalOf({ token_budget: null, tokens_used: 1500 }))).toEqual({ turns: "Tur 3/20", tokens: "1,5 bin token" });
  });

  it("measures the fuller of turns and tokens, kept within 0 and 1", () => {
    expect(goalProgress(goalOf())).toBeCloseTo(0.248);
    expect(goalProgress(goalOf({ turns_used: 15 }))).toBeCloseTo(0.75);
    expect(goalProgress(goalOf({ token_budget: null }))).toBeCloseTo(0.15);
    expect(goalProgress(goalOf({ turns_used: 30 }))).toBe(1);
  });
});

describe("applyGoalEvent", () => {
  const start = (): ChatGoalState => parsed();
  it("takes the event's goal as it is", () => {
    const next = applyGoalEvent(start(), { type: "goal", goal_change: "limited", goal: goalView({ status: "budget_limited", turns_used: 20 }) });
    expect(next.goal).toMatchObject({ status: "budget_limited", turnsUsed: 20 });
    expect(next.continuing).toBe(false);
  });

  it("trusts the goal field for a change it does not know", () => {
    const next = applyGoalEvent(start(), { type: "goal", goal_change: "someday", goal: goalView({ status: "paused", last_note: "bekle" }) });
    expect(next.goal).toMatchObject({ status: "paused", lastNote: "bekle" });
  });

  it("clears the goal on cleared, with or without the field", () => {
    expect(applyGoalEvent(start(), { type: "goal", goal_change: "cleared", goal: null }).goal).toBeNull();
    expect(applyGoalEvent(start(), { type: "goal", goal_change: "cleared" }).goal).toBeNull();
  });

  it("keeps the state for another event, a change without a goal, or a goal it cannot read", () => {
    const state = start();
    expect(applyGoalEvent(state, { type: "notice", message: "Hedef turu 3/20" })).toBe(state);
    expect(applyGoalEvent(state, { type: "goal", goal_change: "paused" })).toBe(state);
    expect(applyGoalEvent(state, { type: "goal", goal_change: "paused", goal: { id: 5 } })).toBe(state);
  });

  it("keeps continuing while the goal stays active", () => {
    const next = applyGoalEvent(start(), { type: "goal", goal_change: "budget", goal: goalView({ max_turns: 30 }) });
    expect(next.continuing).toBe(true);
    expect(next.goal?.maxTurns).toBe(30);
  });
});

describe("the endpoints", () => {
  it("reads by the gateway session, else by the provider session, on the chat's server", async () => {
    mocks.apiJson.mockResolvedValue(body());
    expect((await readChatGoal({ sessionId: "chat-7" }))?.goal?.id).toBe("goal_1");
    expect(mocks.apiJson.mock.calls[0]).toEqual(["gateway", "GET", "/v1/chat/goal?session_id=chat-7"]);
    await readChatGoal({ cliSessionId: "c 1" }, "srv-1");
    expect(mocks.apiJson.mock.calls[1]).toEqual(["gateway", "GET", "/v1/chat/goal?cli_session_id=c%201", undefined, undefined, undefined, "srv-1"]);
  });

  it("remembers a gateway without the endpoint for five minutes, per server", async () => {
    let now = 1000;
    setGoalEndpointClock(() => now);
    mocks.apiJson.mockRejectedValueOnce(missing(404));
    expect(await readChatGoal({ sessionId: "chat-7" })).toBeNull();
    expect(await readChatGoal({ sessionId: "chat-7" })).toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
    mocks.apiJson.mockResolvedValue(body());
    expect(await readChatGoal({ sessionId: "chat-7" }, "srv-1")).not.toBeNull();
    now += CHAT_GOAL_OLD_GATEWAY_RETRY_MS;
    expect(await readChatGoal({ sessionId: "chat-7" })).not.toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledTimes(3);
  });

  it("remembers a router's 405 too, but not a 503", async () => {
    mocks.apiJson.mockRejectedValueOnce(missing(405, "Method Not Allowed\n"));
    expect(await readChatGoal({ sessionId: "chat-7" })).toBeNull();
    expect(await readChatGoal({ sessionId: "chat-7" })).toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
    resetGoalEndpointMemory();
    mocks.apiJson.mockRejectedValueOnce(missing(503));
    await expect(readChatGoal({ sessionId: "chat-7" })).rejects.toMatchObject({ status: 503 });
    mocks.apiJson.mockResolvedValueOnce(body());
    expect(await readChatGoal({ sessionId: "chat-7" })).not.toBeNull();
  });

  // The gateway's own 404 body is {"error": ...}; a route that is not there is the router's plain "404 page not found".
  it("does not remember a 404 the gateway itself wrote, so a passing one hides nothing", async () => {
    const own = missing(404, JSON.stringify({ error: "Bu sohbette hedef yok" }));
    mocks.apiJson.mockRejectedValueOnce(own);
    await expect(readChatGoal({ sessionId: "chat-7" })).rejects.toMatchObject({ status: 404 });
    mocks.apiJson.mockResolvedValueOnce(body());
    expect(await readChatGoal({ sessionId: "chat-7" })).not.toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledTimes(2);
  });

  it("does not remember an answer without the goal field, nor a chat that has no goal", async () => {
    mocks.apiJson.mockResolvedValueOnce({ session_id: "chat-7" });
    expect(await readChatGoal({ sessionId: "chat-7" })).toBeNull();
    mocks.apiJson.mockResolvedValueOnce(body(null));
    expect((await readChatGoal({ sessionId: "chat-7" }))?.goal).toBeNull();
    mocks.apiJson.mockResolvedValueOnce(body());
    expect((await readChatGoal({ sessionId: "chat-7" }))?.goal?.id).toBe("goal_1");
    expect(mocks.apiJson).toHaveBeenCalledTimes(3);
  });

  it("forgets the mark of a server once it answers, and keeps one server's mark from another's", async () => {
    mocks.apiJson.mockRejectedValueOnce(missing(404, "404 page not found\n"));
    expect(await readChatGoal({ sessionId: "chat-7" }, "srv-1")).toBeNull();
    mocks.apiJson.mockResolvedValue(body());
    expect(await readChatGoal({ sessionId: "chat-7" }, "srv-2")).not.toBeNull();
    expect(await readChatGoal({ sessionId: "chat-7" })).not.toBeNull();
    expect(await readChatGoal({ sessionId: "chat-7" }, "srv-1")).toBeNull();
    expect(mocks.apiJson).toHaveBeenCalledTimes(3);
  });

  it("posts an action and a budget, and reads the answer", async () => {
    mocks.apiJson.mockResolvedValue(body(goalView({ status: "paused" }), { continuing: false }));
    expect((await postChatGoalAction("chat-7", "pause"))?.goal?.status).toBe("paused");
    expect(mocks.apiJson.mock.calls[0]).toEqual(["gateway", "POST", "/v1/chat/goal", { session_id: "chat-7", action: "pause" }]);
    await postChatGoalBudget("chat-7", { maxTurns: 30 }, "srv-1");
    expect(mocks.apiJson.mock.calls[1]).toEqual(["gateway", "POST", "/v1/chat/goal/budget", { session_id: "chat-7", max_turns: 30 },
      undefined, undefined, "srv-1"]);
    await postChatGoalBudget("chat-7", { tokenBudget: 80000 });
    expect(mocks.apiJson.mock.calls[2][3]).toEqual({ session_id: "chat-7", token_budget: 80000 });
  });

  it("puts the gateway's own reason in the error line", () => {
    expect(goalErrorText(missing(409, JSON.stringify({ error: "önce bütçeyi artır" })))).toBe("önce bütçeyi artır");
    expect(goalErrorText(missing(400, "{\"error\":\"tur sınırı en çok 50\"}"))).toBe("tur sınırı en çok 50");
    expect(goalErrorText(missing(500, "<html>"))).toBe("Hedef güncellenemedi (HTTP 500).");
    expect(goalErrorText(new Error("ağ yok"))).toBe("Hedef güncellenemedi.");
  });
});

describe("goal events from the streams", () => {
  it("reach every listener until it leaves", () => {
    const seen: string[] = [];
    const leave = subscribeChatGoalEvents((event) => seen.push(String(event.goal_change)));
    publishChatGoalEvent({ type: "goal", goal_change: "paused" });
    leave();
    publishChatGoalEvent({ type: "goal", goal_change: "resumed" });
    expect(seen).toEqual(["paused"]);
  });

  it("are only goal events", () => {
    const listener = vi.fn();
    const leave = subscribeChatGoalEvents(listener);
    publishChatGoalEvent({ type: "notice", message: "x" });
    leave();
    expect(listener).not.toHaveBeenCalled();
  });
});

describe("a closed card", () => {
  it("is remembered per chat and per goal", () => {
    expect(dismissedGoalOf("session:7")).toBeNull();
    dismissGoal("session:7", "goal_1");
    expect(dismissedGoalOf("session:7")).toBe("goal_1");
    expect(dismissedGoalOf("session:8")).toBeNull();
    expect(localStorage.getItem("amadeus.goal-dismissed.session:7")).toBe("goal_1");
  });
});
