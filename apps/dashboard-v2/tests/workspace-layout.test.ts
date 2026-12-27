import { describe, expect, it } from "vitest";
import { chatWorkspaceKey, readWorkspaceDraft, writeWorkspaceDraft, writeWorkspaceScroll, readWorkspaceScroll, type ChatRoute } from "@/lib/chat-workspace";
import { createWorkspaceLayout, selectedWorkspaceRoute, workspaceLayoutReducer as reduce, type WorkspaceLayout, type WorkspaceLayoutAction } from "@/lib/workspace-layout";

const session = (id: number): ChatRoute => ({ page: "chat", sessionId: id });
const draft = (id: number): ChatRoute => ({ page: "chat", sessionId: null, draftId: id });
const keys = (state: WorkspaceLayout, groupId = state.activeGroupId) => state.groups.find((g) => g.id === groupId)!.tabs.map(chatWorkspaceKey);
function initial(...routes: ChatRoute[]) {
  return routes.reduce((s, route) => reduce(s, { type: "open", route }), createWorkspaceLayout());
}
function assertOwners(state: WorkspaceLayout) {
  expect(state.groups.length).toBeGreaterThanOrEqual(1);
  expect(state.groups.length).toBeLessThanOrEqual(2);
  expect(new Set(state.groups.map((g) => g.id)).size).toBe(state.groups.length);
  expect(state.groups.some((g) => g.id === state.activeGroupId)).toBe(true);
  const all = [...state.groups.flatMap((g) => g.tabs.map(chatWorkspaceKey)), ...Object.keys(state.externalTabs)];
  expect(new Set(all).size).toBe(all.length);
  for (const group of state.groups) {
    expect(group.selectedKey === null ? group.tabs.length === 0 : group.tabs.some((route) => chatWorkspaceKey(route) === group.selectedKey)).toBe(true);
  }
  for (const key of Object.keys(state.pendingDetach)) expect(all.includes(key) && !state.externalTabs[key]).toBe(true);
}
function step(state: WorkspaceLayout, action: WorkspaceLayoutAction) {
  const before = JSON.stringify(state);
  const next = reduce(state, action); assertOwners(next);
  expect(JSON.stringify(state)).toBe(before);
  return next;
}

describe("workspace docking layout", () => {
  it.each([
    ["session:1", 2, ["session:2", "session:3", "session:1"]],
    ["session:3", 0, ["session:3", "session:1", "session:2"]],
    ["session:2", -20, ["session:2", "session:1", "session:3"]],
    ["session:2", 999, ["session:1", "session:3", "session:2"]],
  ])("reorders %s at %s without changing the selected conversation", (key, index, expected) => {
    const state = initial(session(1), session(2), session(3));
    const next = step(state, { type: "reorder", key, index, groupId: "primary" });
    expect(keys(next)).toEqual(expected);
    expect(next.groups[0].selectedKey).toBe("session:3");
    expect(keys(state)).toEqual(["session:1", "session:2", "session:3"]);
  });
  it("handles rapid reorder events by current key rather than stale source index", () => {
    let state = initial(session(1), session(2), session(3));
    for (const index of [0, 2, 1, 0, 2, 2]) state = step(state, { type: "reorder", key: "session:3", groupId: "primary", index });
    expect(keys(state)).toEqual(["session:1", "session:2", "session:3"]);
  });
  it("moves a conversation to a second pane without copying its route or scope", () => {
    const route = draft(8);
    const state = initial(session(1), route, session(2));
    const split = step(state, { type: "split", key: "draft:8", newGroupId: "secondary" });
    expect(split.groups).toHaveLength(2);
    expect(selectedWorkspaceRoute(split)).toBe(route);
    expect(keys(split, "primary")).toEqual(["session:1", "session:2"]);
    expect(keys(split, "secondary")).toEqual(["draft:8"]);
    expect(step(split, { type: "split", key: "session:2", newGroupId: "third" })).toBe(split);
    const moved = step(split, { type: "move", key: "draft:8", groupId: "primary", index: 1 });
    expect(moved.groups).toHaveLength(1);
    expect(keys(moved)).toEqual(["session:1", "draft:8", "session:2"]);
    expect(selectedWorkspaceRoute(moved)).toBe(route);
  });
  it("does not create an empty split from a sole tab", () => {
    const state = initial(session(1));
    expect(step(state, { type: "split", key: "session:1", newGroupId: "secondary" })).toBe(state);
  });
  it("opens an existing tab in its owning pane, without moving or duplicating it", () => {
    let state = initial(session(1), session(2));
    state = step(state, { type: "split", key: "session:2", newGroupId: "secondary" });
    state = step(state, { type: "open", route: session(1), groupId: "secondary" });
    expect(state.activeGroupId).toBe("primary"); expect(keys(state)).toEqual(["session:1"]);
  });
  it("selects an adjacent fallback inside an inactive pane without stealing focus", () => {
    let state = initial(session(1), session(2), session(3));
    state = step(state, { type: "split", key: "session:3", newGroupId: "secondary" });
    const next = step(state, { type: "close", key: "session:2" });
    expect(next.activeGroupId).toBe("secondary");
    expect(next.groups[0].selectedKey).toBe("session:1");
    const last = step(next, { type: "close", key: "session:3" });
    expect(last.activeGroupId).toBe("primary"); expect(last.groups).toHaveLength(1);
    const empty = step(last, { type: "close", key: "session:1" });
    expect(empty.groups[0].selectedKey).toBeNull();
  });
  it("keeps draft and scroll scopes untouched even when layout closes or moves a tab", () => {
    writeWorkspaceDraft("draft:731", { text: "unsent fixture", skillIds: [], skills: [] });
    writeWorkspaceScroll("draft:731", 121);
    let state = initial(draft(731), session(1));
    state = step(state, { type: "split", key: "draft:731", newGroupId: "secondary" });
    state = step(state, { type: "move", key: "draft:731", groupId: "primary", index: 0 });
    step(state, { type: "close", key: "draft:731" });
    expect(readWorkspaceDraft("draft:731")?.text).toBe("unsent fixture");
    expect(readWorkspaceScroll("draft:731")).toBe(121);
  });
  it("promotes a background draft in its owning pane, deduplicates sessions and is idempotent", () => {
    let state = initial(session(42), draft(8), session(1));
    state = step(state, { type: "split", key: "session:1", newGroupId: "secondary" });
    state = step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 });
    expect(state.activeGroupId).toBe("secondary");
    expect(keys(state, "primary")).toEqual(["session:42"]);
    const repeated = step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 });
    expect(repeated).toBe(state);
  });
  it("promotes a selected draft and repairs the pane whose duplicate session disappears", () => {
    let state = initial(session(42), draft(8));
    state = step(state, { type: "split", key: "draft:8", newGroupId: "secondary" });
    state = step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 });
    expect(state.groups).toHaveLength(1); expect(state.activeGroupId).toBe("secondary");
    expect(state.groups[0].selectedKey).toBe("session:42");
  });
});

describe("native ownership handshake", () => {
  it("retains the source until a matching ready ACK, then keeps an external owner", () => {
    let state = initial(session(1), session(2));
    state = step(state, { type: "prepareDetach", key: "session:2", transferId: "transfer-a" });
    expect(keys(state)).toContain("session:2");
    expect(step(state, { type: "move", key: "session:2", groupId: "primary", index: 0 })).toBe(state);
    expect(step(state, { type: "commitDetach", key: "session:2", transferId: "stale", windowId: "chat-a" })).toBe(state);
    state = step(state, { type: "commitDetach", key: "session:2", transferId: "transfer-a", windowId: "chat-a" });
    expect(keys(state)).toEqual(["session:1"]);
    expect(state.externalTabs["session:2"].windowId).toBe("chat-a");
    expect(step(state, { type: "open", route: session(2) })).toBe(state);
    expect(step(state, { type: "reattach", key: "session:2", windowId: "wrong" })).toBe(state);
    state = step(state, { type: "reattach", key: "session:2", windowId: "chat-a", index: 0 });
    expect(keys(state)).toEqual(["session:2", "session:1"]);
    expect(state.externalTabs).toEqual({});
  });
  it("rolls back on timeout without losing the selected tab and ignores a late ACK", () => {
    let state = initial(session(1));
    state = step(state, { type: "prepareDetach", key: "session:1", transferId: "transfer-a" });
    state = step(state, { type: "rollbackDetach", key: "session:1", transferId: "transfer-a" });
    expect(selectedWorkspaceRoute(state)).toEqual(session(1));
    expect(step(state, { type: "commitDetach", key: "session:1", transferId: "transfer-a", windowId: "chat-a" })).toBe(state);
  });
  it("ignores stale rollback when another transfer is pending", () => {
    let state = initial(session(1));
    state = step(state, { type: "prepareDetach", key: "session:1", transferId: "transfer-a" });
    state = step(state, { type: "rollbackDetach", key: "session:1", transferId: "transfer-a" });
    state = step(state, { type: "prepareDetach", key: "session:1", transferId: "transfer-b" });
    expect(step(state, { type: "rollbackDetach", key: "session:1", transferId: "transfer-a" })).toBe(state);
  });
  it("invalidates draft transfers on promotion so stale child ACKs cannot remove the new session", () => {
    let state = initial(draft(8));
    state = step(state, { type: "prepareDetach", key: "draft:8", transferId: "transfer-a" });
    state = step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 });
    expect(state.pendingDetach).toEqual({}); expect(keys(state)).toEqual(["session:42"]);
    expect(step(state, { type: "commitDetach", key: "draft:8", transferId: "transfer-a", windowId: "chat-a" })).toBe(state);
  });
  it("only clears external ownership when the actual owner window closes", () => {
    let state = initial(session(1));
    state = step(state, { type: "prepareDetach", key: "session:1", transferId: "transfer-a" });
    state = step(state, { type: "commitDetach", key: "session:1", transferId: "transfer-a", windowId: "chat-a" });
    expect(step(state, { type: "externalClosed", key: "session:1", windowId: "wrong" })).toBe(state);
    state = step(state, { type: "externalClosed", key: "session:1", windowId: "chat-a" });
    expect(state.externalTabs).toEqual({});
    expect(keys(step(state, { type: "open", route: session(1) }))).toEqual(["session:1"]);
  });
});


describe("ownership edge cases", () => {
  it("drops a prepared transfer when its source is deliberately closed", () => {
    let state = initial(session(1));
    state = step(state, { type: "prepareDetach", key: "session:1", transferId: "transfer-a" });
    state = step(state, { type: "close", key: "session:1" });
    expect(state.pendingDetach).toEqual({});
    expect(step(state, { type: "commitDetach", key: "session:1", transferId: "transfer-a", windowId: "chat-a" })).toBe(state);
  });
  it("promotes an externally owned draft without giving the local layout ownership", () => {
    let state = initial(draft(8));
    state = step(state, { type: "prepareDetach", key: "draft:8", transferId: "transfer-a" });
    state = step(state, { type: "commitDetach", key: "draft:8", transferId: "transfer-a", windowId: "chat-a" });
    state = step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 });
    expect(keys(state)).toEqual([]);
    expect(state.externalTabs["session:42"].windowId).toBe("chat-a");
    expect(state.externalTabs["session:42"].route).toEqual(session(42));
    expect(step(state, { type: "promoteDraft", draftId: 8, sessionId: 42 })).toBe(state);
  });
  it("maintains selection, immutable input and unique ownership through deterministic mixed events", () => {
    let state = initial(session(1), draft(1), session(2));
    let seed = 731;
    const random = (bound: number) => { seed = (seed * 1664525 + 1013904223) >>> 0; return seed % bound; };
    for (let i = 0; i < 240; i++) {
      const localKeys = state.groups.flatMap((group) => group.tabs.map(chatWorkspaceKey));
      const key = localKeys[random(Math.max(localKeys.length, 1))] ?? "session:404";
      const groupId = state.groups[random(state.groups.length)].id;
      const externalKey = Object.keys(state.externalTabs)[0] ?? "session:404";
      const pendingKey = Object.keys(state.pendingDetach)[0] ?? "session:404";
      const actions: WorkspaceLayoutAction[] = [
        { type: "open", route: random(2) ? session(random(6) + 1) : draft(random(4) + 1), groupId },
        { type: "activate", groupId },
        { type: "reorder", key, groupId, index: random(8) - 2 },
        { type: "move", key, groupId, index: random(8) },
        { type: "split", key, newGroupId: groupId === "primary" ? "secondary" : "primary" },
        { type: "close", key },
        { type: "promoteDraft", draftId: random(4) + 1, sessionId: random(6) + 1 },
        { type: "prepareDetach", key, transferId: `transfer-${i}` },
        { type: "commitDetach", key: pendingKey, transferId: state.pendingDetach[pendingKey]?.transferId ?? "stale", windowId: "chat-a" },
        { type: "rollbackDetach", key: pendingKey, transferId: state.pendingDetach[pendingKey]?.transferId ?? "stale" },
        { type: "reattach", key: externalKey, windowId: "chat-a", groupId },
        { type: "externalClosed", key: externalKey, windowId: "chat-a" },
      ];
      state = step(state, actions[random(actions.length)]);
    }
  });
});
