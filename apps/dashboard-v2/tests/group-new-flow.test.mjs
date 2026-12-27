import assert from "node:assert/strict";
import test from "node:test";
import { runAfterDirtyEditorApproval } from "../src/components/app/app-dirty-guard.ts";
import { INITIAL_ROUTE_HISTORY, routeHistoryReducer } from "../src/app-route-history.ts";
import { createGroupWithFirstMessage, newGroupRoomID } from "../src/components/app/group-new-flow.ts";
import { hasActiveRoomBrandAccount } from "../src/components/app/group-brand-data.ts";
import { groupMessagePayload } from "../src/components/app/group-message-send.ts";
import { groupPostWarning } from "../src/components/app/group-notice.ts";

test("group post warnings explain when no agent was selected to reply", () => {
  assert.equal(groupPostWarning({ no_mentions: true }), "Hiçbir bot yanıtlamak için seçilmedi. Bir botu @ ile etiketle.");
  assert.equal(groupPostWarning({}), null);
});

test("brand room options require an active subscription CLI account with a command", () => {
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-api", brand: "codex", active: true, auth: "api-key", command: "codex" },
  ]), false);
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-oauth", brand: "codex", active: true, auth: "oauth-token", command: "codex" },
  ]), false);
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-cli", brand: "codex", active: true, auth: "subscription-cli", command: "codex" },
  ]), true);
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-legacy", brand: "codex", active: true, command: "codex" },
  ]), true);
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-off", brand: "codex", active: false, auth: "subscription-cli", command: "codex" },
  ]), false);
  assert.equal(hasActiveRoomBrandAccount("codex", [
    { id: "codex-no-command", brand: "codex", active: true, auth: "subscription-cli", command: " " },
  ]), false);
});

test("declining dirty editor approval prevents navigating to the new group screen", () => {
  let navigated = false;
  const ran = runAfterDirtyEditorApproval(true, () => false, () => { navigated = true; });

  assert.equal(ran, false);
  assert.equal(navigated, false);
});

test("waits for async dirty editor approval before navigating", async () => {
  let resolveApproval;
  let navigated = false;
  const approved = runAfterDirtyEditorApproval(true,
    () => new Promise((resolve) => { resolveApproval = resolve; }),
    () => { navigated = true; });

  assert.equal(navigated, false);
  resolveApproval(true);
  assert.equal(await approved, true);
  assert.equal(navigated, true);
});

test("the new group screen becomes the created group route without leaving a blank screen in history", () => {
  const opened = routeHistoryReducer(INITIAL_ROUTE_HISTORY, { type: "navigate", route: { page: "group-new" } });
  assert.deepEqual(opened.routes[opened.index], { page: "group-new" });

  const created = routeHistoryReducer(opened, { type: "replace", route: { page: "group-chat", groupId: "rm-created" } });
  assert.deepEqual(created.routes[created.index], { page: "group-chat", groupId: "rm-created" });
  assert.deepEqual(created.routes, [INITIAL_ROUTE_HISTORY.routes[0], { page: "group-chat", groupId: "rm-created" }]);
});

test("a failed first message keeps its text and error for the group composer", async () => {
  const calls = [];
  const roomID = "rm-0123456789abcdef";
  const outcome = await createGroupWithFirstMessage({
    roomID,
    managerID: "amadeus",
    selectedAgentIDs: ["codex"],
    workDir: "/workspace",
    firstMessage: "  Review this change  ",
    agents: [{ id: "codex", name: "Codex" }],
  }, {
    create: async (managerID, workDir, selectedRoomID) => {
      calls.push(["create", managerID, workDir, selectedRoomID]);
      return { id: "group-1", start_error: "" };
    },
    get: async () => { throw new Error("not expected"); },
    invite: async (groupID, agentID) => { calls.push(["invite", groupID, agentID]); },
    post: async (groupID, message, dispatchTo) => {
      calls.push(["post", groupID, message, dispatchTo]);
      throw new Error("gateway unavailable");
    },
  });

  assert.deepEqual(calls, [
    ["create", "amadeus", "/workspace", roomID],
    ["invite", "group-1", "codex"],
    ["post", "group-1", "Review this change", ["amadeus", "codex"]],
  ]);
  assert.deepEqual(outcome, {
    group: { id: "group-1", start_error: "" },
    inviteFailures: [],
    firstMessageFailure: {
      draft: "  Review this change  ",
      dispatchTo: ["amadeus", "codex"],
      error: "İlk mesaj gönderilemedi: gateway unavailable",
    },
  });
});

test("brand participants retain their IDs and readable names during group creation", async () => {
  const calls = [];
  const outcome = await createGroupWithFirstMessage({
    roomID: "rm-brand-selection",
    managerID: "amadeus",
    selectedAgentIDs: ["brand:claude", "brand:codex"],
    workDir: "/workspace",
    firstMessage: "Check the plan",
    agents: [{ id: "amadeus", name: "Amadeus" }],
  }, {
    create: async () => ({ id: "rm-brand-selection" }),
    get: async () => { throw new Error("not expected"); },
    invite: async (_groupID, participantID) => {
      calls.push(participantID);
      if (participantID === "brand:claude") throw new Error("Etkin hesap yok");
    },
    post: async (_groupID, _message, dispatchTo) => {
      calls.push(dispatchTo);
      return { seq: 1 };
    },
  });

  assert.deepEqual(calls, ["brand:claude", "brand:codex", ["amadeus", "brand:claude", "brand:codex"]]);
  assert.deepEqual(outcome.inviteFailures, ["Claude: Etkin hesap yok"]);
});

test("a recovered first message keeps its original recipients after the draft is edited", () => {
  assert.deepEqual(groupMessagePayload("  A different request  ", ["amadeus", "codex"]), {
    message: "A different request",
    dispatch_to: ["amadeus", "codex"],
  });
  assert.deepEqual(groupMessagePayload("@reviewer normal mesaj"), { message: "@reviewer normal mesaj" });
});

test("a group creation failure rejects before invitations and message posting", async () => {
  const calls = [];
  await assert.rejects(createGroupWithFirstMessage({
    roomID: "rm-0123456789abcdef",
    managerID: "amadeus",
    selectedAgentIDs: ["codex"],
    workDir: "/workspace",
    firstMessage: "Review this change",
    agents: [{ id: "codex", name: "Codex" }],
  }, {
    create: async (_managerID, _workDir, roomID) => { calls.push(["create", roomID]); throw new Error("cannot create group"); },
    get: async (roomID) => { calls.push(["get", roomID]); throw new Error("not found"); },
    invite: async () => { calls.push("invite"); },
    post: async () => { calls.push("post"); return { seq: 1 }; },
  }), /cannot create group/);
  assert.deepEqual(calls, [["create", "rm-0123456789abcdef"], ["get", "rm-0123456789abcdef"]]);
});

test("a no-mentions response is included in the new group notice", async () => {
  const outcome = await createGroupWithFirstMessage({
    roomID: "rm-0123456789abcdef",
    managerID: "amadeus",
    selectedAgentIDs: [],
    workDir: "/workspace",
    firstMessage: "Review this change",
    agents: [],
  }, {
    create: async () => ({ id: "group-1" }),
    get: async () => { throw new Error("not expected"); },
    invite: async () => {},
    post: async () => ({ seq: 1, no_mentions: true }),
  });

  assert.deepEqual(outcome.inviteFailures, ["Hiçbir bot yanıtlamak için seçilmedi. Bir botu @ ile etiketle."]);
});

test("room IDs use the gateway's rm-hex format and recover a created room after a lost response", async () => {
  const roomID = newGroupRoomID();
  assert.match(roomID, /^rm-[0-9a-f]{16}$/);
  const calls = [];
  const input = {
    roomID,
    managerID: "amadeus",
    selectedAgentIDs: ["codex"],
    workDir: "/workspace",
    firstMessage: "Review this change",
    agents: [{ id: "codex", name: "Codex" }],
  };

  await assert.rejects(createGroupWithFirstMessage(input, {
    create: async (_managerID, _workDir, selectedRoomID) => {
      calls.push(["create", selectedRoomID]);
      throw new Error("network timeout");
    },
    get: async (selectedRoomID) => {
      calls.push(["get", selectedRoomID]);
      throw new Error("gateway unavailable");
    },
    invite: async () => { throw new Error("not expected"); },
    post: async () => { throw new Error("not expected"); },
  }), /network timeout/);

  const outcome = await createGroupWithFirstMessage(input, {
    create: async (_managerID, _workDir, selectedRoomID) => {
      calls.push(["retry", selectedRoomID]);
      throw new Error("room already exists");
    },
    get: async (selectedRoomID) => {
      calls.push(["recover", selectedRoomID]);
      return { id: selectedRoomID, kind: "group", start_error: "" };
    },
    invite: async (groupID, agentID) => { calls.push(["invite", groupID, agentID]); },
    post: async (groupID, message) => { calls.push(["post", groupID, message]); return { seq: 1 }; },
  });

  assert.deepEqual(calls, [
    ["create", roomID],
    ["get", roomID],
    ["retry", roomID],
    ["recover", roomID],
    ["invite", roomID, "codex"],
    ["post", roomID, "Review this change"],
  ]);
  assert.equal(outcome.group.id, roomID);
});
