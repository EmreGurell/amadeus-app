import assert from "node:assert/strict";
import test from "node:test";
import {
  chatDeletionDisabled,
  chatDeletionErrorMessage,
  chatDeletionTarget,
  ATTACHMENT_RELEASE_INTERVAL_MS,
  newChatRoute,
  releaseDueChatAttachments,
  requestChatDeletion,
  shouldNavigateAfterChatDeletion,
} from "../src/components/app/chat-deletion.ts";
import { groupSessionsByProject } from "../src/components/app/chat-session-groups.ts";
import { normalizeProjectPath } from "../src/lib/project-path.ts";
import { subscribeToChatChanges } from "../src/components/app/chat-change-stream.ts";
import { subscribeToAutomationChanges } from "../src/components/app/automations/automation-change-stream.ts";
import { parseChangeStreamLine } from "../src/components/app/change-stream.ts";
import { INITIAL_ROUTE_HISTORY, routeHistoryReducer } from "../src/app-route-history.ts";
import { createChatSessionStreamLifecycle, getStreamingChatSessionIds, setChatSessionStream } from "../src/lib/chat-session-runtime.ts";
import { clearSessionStorageArtifacts, sessionTargetStorageKey } from "../src/lib/chat-session-storage.ts";
import { INITIAL_SIDEBAR_DATA_STATE, sidebarDataReducer } from "../src/hooks/sidebar-data-state.ts";

test("thread menu selection opens confirmation and confirmation sends DELETE", async () => {
  const target = chatDeletionTarget({ id: 31, title: "Sürüm planı", hasBranches: false });
  const requests = [];
  await requestChatDeletion(target.id, async (path) => { requests.push({ method: "DELETE", path }); });
  assert.deepEqual(target, { id: 31, title: "Sürüm planı", hasBranches: false });
  assert.deepEqual(requests, [{ method: "DELETE", path: "/chat/sessions/31" }]);
});

test("chat deletion does not depend on an attachment release response", async () => {
  const requests = [];
  const result = await requestChatDeletion(31, async (path) => {
    requests.push(path);
    assert.equal(path, "/chat/sessions/31");
    return { status: "deleted", released_attachment_ids: ["ignored-old-flow"] };
  });
  assert.equal(result, undefined);
  assert.deepEqual(requests, ["/chat/sessions/31"]);
});

test("release-due cycle acknowledges only after the gateway release succeeds", async () => {
  let queued = ["attachment-1", "attachment-2"];
  const calls = [];
  const released = await releaseDueChatAttachments({
    getDue: async () => { calls.push(["due"]); return { ids: queued }; },
    release: async (ids) => { calls.push(["release", ids]); return { status: 204 }; },
    acknowledge: async (ids) => { calls.push(["ack", ids]); queued = queued.filter((id) => !ids.includes(id)); },
  });

  assert.deepEqual(released, ["attachment-1", "attachment-2"]);
  assert.deepEqual(calls, [
    ["due"],
    ["release", ["attachment-1", "attachment-2"]],
    ["ack", ["attachment-1", "attachment-2"]],
    ["due"],
  ]);
  assert.deepEqual(queued, []);
  assert.equal(ATTACHMENT_RELEASE_INTERVAL_MS, 60 * 60 * 1000);
});

test("release-due releases and acknowledges each fetched group before fetching the next", async () => {
  let queued = Array.from({ length: 205 }, (_, index) => `attachment-${index + 1}`);
  const calls = [];
  const released = await releaseDueChatAttachments({
    getDue: async () => { calls.push(["due"]); return { ids: queued.slice(0, 100) }; },
    release: async (ids) => { calls.push(["release", ids]); },
    acknowledge: async (ids) => {
      calls.push(["ack", ids]);
      queued = queued.filter((id) => !ids.includes(id));
    },
  });

  assert.equal(released.length, 205);
  assert.deepEqual(calls.filter(([kind]) => kind === "release").map(([, ids]) => ids.length), [100, 100, 5]);
  assert.deepEqual(calls.filter(([kind]) => kind === "ack").map(([, ids]) => ids.length), [100, 100, 5]);
  assert.equal(calls.filter(([kind]) => kind === "due").length, 4);
  assert.deepEqual(queued, []);
});

test("a failed later release keeps that group unacknowledged after earlier groups succeed", async () => {
  const queued = Array.from({ length: 150 }, (_, index) => `attachment-${index + 1}`);
  const acknowledgements = [];
  let releaseCalls = 0;
  await assert.rejects(releaseDueChatAttachments({
    getDue: async () => ({ ids: queued.slice(acknowledgements.flat().length, acknowledgements.flat().length + 100) }),
    release: async () => {
      releaseCalls += 1;
      if (releaseCalls === 2) throw new Error("gateway unavailable");
    },
    acknowledge: async (ids) => { acknowledgements.push(ids); },
  }), /gateway unavailable/);

  assert.equal(releaseCalls, 2);
  assert.equal(acknowledgements.length, 1);
  assert.equal(acknowledgements[0].length, 100);
});

test("one release-due cycle stops after its bounded number of successful groups", async () => {
  let dueCalls = 0;
  let releaseCalls = 0;
  let acknowledgeCalls = 0;
  const released = await releaseDueChatAttachments({
    getDue: async () => {
      dueCalls += 1;
      return { ids: [`attachment-${dueCalls}`] };
    },
    release: async () => { releaseCalls += 1; },
    acknowledge: async () => { acknowledgeCalls += 1; },
  });

  assert.equal(released.length, 10);
  assert.equal(dueCalls, 10);
  assert.equal(releaseCalls, 10);
  assert.equal(acknowledgeCalls, 10);
});

test("gateway release 404 leaves the attachment queue unacknowledged", async () => {
  const queued = ["attachment-missing-route"];
  let ackCalls = 0;
  await assert.rejects(releaseDueChatAttachments({
    getDue: async () => ({ ids: queued }),
    release: async () => { throw Object.assign(new Error("not found"), { status: 404 }); },
    acknowledge: async () => { ackCalls += 1; },
  }), /not found/);

  assert.deepEqual(queued, ["attachment-missing-route"]);
  assert.equal(ackCalls, 0);
});

test("release-due cycle does not call gateway release for an empty queue", async () => {
  const calls = [];
  const released = await releaseDueChatAttachments({
    getDue: async () => { calls.push(["due"]); return { ids: [] }; },
    release: async (ids) => { calls.push(["release", ids]); },
    acknowledge: async (ids) => { calls.push(["ack", ids]); },
  });

  assert.deepEqual(released, []);
  assert.deepEqual(calls, [["due"]]);
});

test("release failure leaves the persistent queue unacknowledged for the next cycle", async () => {
  const queued = ["attachment-1"];
  let ackCalls = 0;
  await assert.rejects(releaseDueChatAttachments({
    getDue: async () => ({ ids: queued }),
    release: async () => { throw Object.assign(new Error("gateway unavailable"), { status: 503 }); },
    acknowledge: async () => { ackCalls += 1; },
  }), /gateway unavailable/);

  assert.deepEqual(queued, ["attachment-1"]);
  assert.equal(ackCalls, 0);
});

test("deleting the open conversation moves to the existing new chat route", () => {
  assert.equal(shouldNavigateAfterChatDeletion(31, 31), true);
  assert.equal(shouldNavigateAfterChatDeletion(32, 31), false);
  assert.deepEqual(newChatRoute(8), { page: "chat", sessionId: null, draftId: 8 });
});

test("a streaming conversation cannot be deleted", () => {
  const stream = {};
  setChatSessionStream(31, stream, true);
  assert.equal(getStreamingChatSessionIds().has(31), true);
  assert.equal(chatDeletionDisabled(getStreamingChatSessionIds().has(31), false), true);
  assert.equal(chatDeletionDisabled(false, true), true);
  assert.equal(chatDeletionDisabled(false, false), false);
  setChatSessionStream(31, stream, false);
});

test("a pending cancellation keeps deletion disabled and an old stream cannot release a newer one", async () => {
  const oldStream = {};
  const newStream = {};
  let finishCancel;
  const cancellation = new Promise((resolve) => { finishCancel = resolve; });
  setChatSessionStream(32, oldStream, true);
  const cancelOldStream = cancellation.then(() => setChatSessionStream(32, oldStream, false));

  assert.equal(chatDeletionDisabled(getStreamingChatSessionIds().has(32), false), true);
  setChatSessionStream(32, newStream, true);
  setChatSessionStream(32, oldStream, false);
  assert.equal(getStreamingChatSessionIds().has(32), true);

  finishCancel();
  await cancelOldStream;
  assert.equal(getStreamingChatSessionIds().has(32), true);
  setChatSessionStream(32, newStream, false);
  assert.equal(getStreamingChatSessionIds().has(32), false);
});

test("a stopped chat stays locked until its final persistence settles", async () => {
  for (const shouldReject of [false, true]) {
    const sessionId = shouldReject ? 34 : 33;
    const stream = {};
    const lifecycle = createChatSessionStreamLifecycle(stream);
    lifecycle.trackSession(sessionId);

    let finishSave;
    const save = new Promise((resolve, reject) => {
      finishSave = shouldReject ? () => reject(new Error("save failed")) : resolve;
    });
    const pendingWrite = lifecycle.trackPersistence(save);
    let finishCancel;
    const cancel = new Promise((resolve) => { finishCancel = resolve; });
    finishCancel();
    await cancel;
    lifecycle.markDone();
    lifecycle.finishSend();

    assert.equal(getStreamingChatSessionIds().has(sessionId), true);
    finishSave();
    if (shouldReject) await assert.rejects(pendingWrite, /save failed/);
    else await pendingWrite;
    assert.equal(getStreamingChatSessionIds().has(sessionId), false);
  }
});

test("deletion clears only that session's local target key", () => {
  const removed = [];
  clearSessionStorageArtifacts(31, { removeItem: (key) => removed.push(key) });
  assert.deepEqual(removed, [sessionTargetStorageKey(31)]);
  assert.equal(sessionTargetStorageKey(31), "amadeus.v2.sessionTarget.31");
});

test("a child remains a normal sidebar row when its parent has been deleted", () => {
  const groups = groupSessionsByProject([], [{
    id: 52,
    title: "Dallanmış sohbet",
    created_at: "2026-09-30T10:00:00.000Z",
    project_id: null,
    parent_session_id: 51,
  }]);
  assert.equal(groups[0].threads.length, 1);
  assert.deepEqual(groups[0].threads[0], {
    id: 52,
    title: "Dallanmış sohbet",
    updatedAt: "2026-09-30T10:00:00.000Z",
    hasBranches: false,
  });
});

test("project paths expand home, normalize separators, and group rooms beneath their project", () => {
  assert.equal(normalizeProjectPath("~\\Documents\\Amadeus\\", "/Users/ada/"), "/Users/ada/Documents/Amadeus");
  assert.equal(normalizeProjectPath("C:\\Users\\ada\\Amadeus\\", "C:/Users/ada/"), "C:/Users/ada/Amadeus");

  const groups = groupSessionsByProject([
    { id: 7, name: "Amadeus", repo_path: "~/Documents/Amadeus/" },
  ], [], [{
    id: "group-1",
    kind: "group",
    work_dir: "/Users/ada/Documents//Amadeus\\apps/dashboard-v2/",
    created_at: "2026-10-01T10:00:00.000Z",
    participants: [],
  }], "/Users/ada");

  assert.equal(groups.length, 1);
  assert.equal(groups[0].key, "project:7");
  assert.deepEqual(groups[0].groupChats.map((room) => room.id), ["group-1"]);
});

test("sidebar regrouping applies the home path when it arrives after room data", () => {
  const loaded = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, {
    type: "loadSucceeded",
    projects: [{ id: 7, name: "Amadeus", repo_path: "~/Documents/Amadeus" }],
    sessions: [],
    rooms: [{
      id: "group-1",
      kind: "group",
      work_dir: "/Users/ada/Documents/Amadeus",
      created_at: "2026-10-01T10:00:00.000Z",
      participants: [],
    }],
  });
  assert.equal(loaded.repos.find((repo) => repo.key === "project:7").groupChats, undefined);
  assert.deepEqual(loaded.repos.find((repo) => repo.key === "no-project").groupChats.map((room) => room.id), ["group-1"]);

  const regrouped = sidebarDataReducer(loaded, { type: "homeDirLoaded", homeDir: "/Users/ada" });
  assert.deepEqual(regrouped.repos.find((repo) => repo.key === "project:7").groupChats.map((room) => room.id), ["group-1"]);
  assert.equal(regrouped.repos.some((repo) => repo.key === "no-project"), false);
});

test("chat change stream parses the backend formatEvent wire fields", () => {
  assert.deepEqual(parseChangeStreamLine('data: {"id":9,"collection":"chat_sessions","entity_id":"31","kind":"deleted","created_at":"2026-09-30T10:00:00.000Z"}'), {
    type: "change",
    change: { cursor: 9, collection: "chat_sessions", entityId: "31", kind: "deleted", at: "2026-09-30T10:00:00.000Z" },
  });
  assert.deepEqual(parseChangeStreamLine('data: {"cursor":9}', "ready"), { type: "ready", cursor: 9 });
  assert.deepEqual(parseChangeStreamLine('data: {"cursor":10}', "reset"), { type: "reset", cursor: 10 });
  assert.equal(parseChangeStreamLine('data: {"id":9,"collection":"chat_sessions","entity_id":"31","action":"deleted"}'), null);
});

test("chat change stream delivers a deleted session id to the app", () => {
  let onLine;
  const deleted = [];
  const stop = subscribeToChatChanges((_service, _method, _path, _body, listener) => {
    onLine = listener;
    return { done: new Promise(() => {}), cancel: async () => undefined };
  }, () => undefined, (sessionId) => deleted.push(sessionId));
  onLine('event: change');
  onLine('data: {"id":10,"collection":"chat_sessions","entity_id":"42","kind":"deleted","created_at":"2026-09-30T10:00:00.000Z"}');
  assert.deepEqual(deleted, [42]);
  stop();
});

test("an updated chat event keeps the loaded sidebar visible while quietly refreshing", async () => {
  let onLine;
  let sidebar = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, {
    type: "loadSucceeded",
    projects: [{ id: 7, name: "Amadeus" }],
    sessions: [{ id: 31, title: "Önceki başlık", created_at: "2026-09-30T10:00:00.000Z", project_id: 7, parent_session_id: null }],
  });
  let refreshes = 0;
  const stop = subscribeToChatChanges((_service, _method, _path, _body, listener) => {
    onLine = listener;
    return { done: new Promise(() => {}), cancel: async () => undefined };
  }, () => {
    refreshes += 1;
    sidebar = sidebarDataReducer(sidebar, { type: "loadStarted" });
  }, () => undefined);

  onLine("event: change");
  onLine('data: {"id":11,"collection":"chat_sessions","entity_id":"31","kind":"updated","created_at":"2026-09-30T10:01:00.000Z"}');
  onLine("event: change");
  onLine('data: {"id":12,"collection":"chat_sessions","entity_id":"31","kind":"updated","created_at":"2026-09-30T10:01:01.000Z"}');
  await new Promise((resolve) => setTimeout(resolve, 220));

  assert.equal(refreshes, 1);
  assert.equal(sidebar.status, "ready");
  assert.equal(sidebar.repos[0].threads[0].title, "Önceki başlık");
  assert.equal(sidebar.repos[0].threads[0].id, 31);

  sidebar = sidebarDataReducer(sidebar, {
    type: "loadSucceeded",
    projects: [{ id: 7, name: "Amadeus" }],
    sessions: [{ id: 31, title: "Yeni başlık", created_at: "2026-09-30T10:01:00.000Z", project_id: 7, parent_session_id: null }],
  });
  assert.equal(sidebar.repos[0].threads[0].title, "Yeni başlık");
  stop();
});

test("a failed background sidebar refresh keeps the prior list and ready state", () => {
  const loaded = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, {
    type: "loadSucceeded",
    projects: [{ id: 7, name: "Amadeus" }],
    sessions: [{ id: 31, title: "Sohbet", created_at: "2026-09-30T10:00:00.000Z", project_id: 7, parent_session_id: null }],
  });
  const failed = sidebarDataReducer(sidebarDataReducer(loaded, { type: "loadStarted" }), { type: "loadFailed" });

  assert.equal(failed.status, "ready");
  assert.equal(failed.repos[0].threads[0].id, 31);
});

test("shared change stream refreshes on reset and reconnects from the latest cursor", async () => {
  const streams = [];
  let refreshCount = 0;
  const stop = subscribeToChatChanges((_service, _method, path, _body, onLine) => {
    let finish;
    const record = { path, onLine, cancelled: false };
    streams.push(record);
    const done = new Promise((resolve) => { finish = resolve; });
    record.finish = finish;
    return { done, cancel: async () => { record.cancelled = true; } };
  }, () => { refreshCount += 1; }, () => undefined);

  streams[0].onLine("event: reset");
  streams[0].onLine('data: {"cursor":12}');
  streams[0].onLine("event: ready");
  streams[0].onLine('data: {"cursor":12}');
  await new Promise((resolve) => setTimeout(resolve, 220));
  assert.equal(refreshCount, 1);
  streams[0].onLine("event: change");
  streams[0].onLine('data: {"id":14,"collection":"chat_sessions","entity_id":"42","kind":"deleted","created_at":"2026-09-30T10:00:00.000Z"}');
  streams[0].finish();
  await new Promise((resolve) => setTimeout(resolve, 1_200));

  assert.equal(streams[0].path, "/events/stream");
  assert.equal(streams[1].path, "/events/stream?cursor=14");
  stop();
  assert.equal(streams[1].cancelled, true);
});

test("reset followed by ready coalesces chat and automation refreshes", async () => {
  const listeners = [];
  const apiStream = (_service, _method, _path, _body, onLine) => {
    listeners.push(onLine);
    return { done: new Promise(() => {}), cancel: async () => undefined };
  };
  let chatRefreshes = 0;
  let automationRefreshes = 0;
  const stopChat = subscribeToChatChanges(apiStream, () => { chatRefreshes += 1; }, () => undefined);
  const stopAutomation = subscribeToAutomationChanges(apiStream, () => { automationRefreshes += 1; });

  for (const onLine of listeners) {
    onLine("event: reset");
    onLine('data: {"cursor":12}');
    onLine("event: ready");
    onLine('data: {"cursor":12}');
  }
  await new Promise((resolve) => setTimeout(resolve, 220));

  assert.equal(chatRefreshes, 1);
  assert.equal(automationRefreshes, 1);
  stopChat();
  stopAutomation();
});

test("deleting a chat removes every route entry and back skips deleted sessions", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 44 } });
  history = routeHistoryReducer(history, { type: "chatDeleted", sessionId: 31 });

  assert.deepEqual(history.routes.map((route) => route.page === "chat" ? route.sessionId : route.page), [null, "search", 44]);
  assert.equal(history.index, 2);
  assert.equal(history.deletedSessionIds.has(31), true);
  history = routeHistoryReducer(history, { type: "back" });
  assert.equal(history.routes[history.index].page, "search");

  const staleHistory = {
    routes: [{ page: "search" }, { page: "chat", sessionId: 31 }, { page: "chat", sessionId: 44 }],
    index: 2,
    deletedSessionIds: new Set([31]),
    deletedGroupIds: new Set(),
  };
  const skipped = routeHistoryReducer(staleHistory, { type: "back" });
  assert.equal(skipped.index, 0);
});

test("deleting the open chat pushes a new draft after the prior route", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 5 } });
  history = routeHistoryReducer(history, { type: "chatDeleted", sessionId: 5 });
  history = routeHistoryReducer(history, { type: "navigate", route: newChatRoute(9) });

  assert.deepEqual(history.routes[history.index], newChatRoute(9));
  history = routeHistoryReducer(history, { type: "back" });
  assert.deepEqual(history.routes[history.index], { page: "search" });
});

test("a successful session refresh removes stale chat routes, keeps drafts, and preserves the prior route", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 42 } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });
  history = routeHistoryReducer(history, { type: "sessionsRefreshed", sessionIds: [42] });

  assert.deepEqual(history.routes.map((route) => route.page === "chat" ? route.sessionId : route.page), [null, "search", 42]);
  assert.equal(history.index, 2);
  assert.equal(history.deletedSessionIds.has(31), true);
  history = routeHistoryReducer(history, { type: "navigate", route: newChatRoute(10) });
  history = routeHistoryReducer(history, { type: "back" });
  assert.deepEqual(history.routes[history.index], { page: "chat", sessionId: 42 });
});

test("a failed session refresh leaves chat routes unchanged", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });

  const refreshed = routeHistoryReducer(history, { type: "sessionsRefreshed", sessionIds: null });
  assert.equal(refreshed, history);
});

test("a successful session refresh keeps an open draft route while pruning stale chats", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 31 } });
  const draft = newChatRoute(11);
  history = routeHistoryReducer(history, { type: "navigate", route: draft });

  history = routeHistoryReducer(history, { type: "sessionsRefreshed", sessionIds: [] });

  assert.deepEqual(history.routes[history.index], draft);
  assert.equal(history.routes.some((route) => route.page === "chat" && route.sessionId === 31), false);
});

test("deleting a group removes every matching route and keeps the active route index", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-2" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "chat", sessionId: 45 } });

  history = routeHistoryReducer(history, { type: "groupDeleted", groupId: "group-1" });

  assert.deepEqual(history.routes, [
    INITIAL_ROUTE_HISTORY.routes[0],
    { page: "search" },
    { page: "group-chat", groupId: "group-2" },
    { page: "chat", sessionId: 45 },
  ]);
  assert.equal(history.index, 3);
  assert.equal(history.deletedGroupIds.has("group-1"), true);
  assert.equal(routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } }), history);
  history = routeHistoryReducer(history, { type: "back" });
  assert.deepEqual(history.routes[history.index], { page: "group-chat", groupId: "group-2" });
});

test("deleting the open group replaces it with a new chat after pruning its other entries", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  const replacementRoute = newChatRoute(19);

  history = routeHistoryReducer(history, { type: "groupDeleted", groupId: "group-1", replacementRoute });

  assert.deepEqual(history.routes, [INITIAL_ROUTE_HISTORY.routes[0], { page: "search" }, replacementRoute]);
  assert.equal(history.index, 2);
  history = routeHistoryReducer(history, { type: "back" });
  assert.deepEqual(history.routes[history.index], { page: "search" });
  history = routeHistoryReducer(history, { type: "forward" });
  assert.deepEqual(history.routes[history.index], replacementRoute);
});

test("a successful room refresh prunes missing groups and replaces an open missing group", () => {
  let history = INITIAL_ROUTE_HISTORY;
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "search" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-2" } });
  history = routeHistoryReducer(history, { type: "navigate", route: { page: "group-chat", groupId: "group-1" } });
  const replacementRoute = newChatRoute(20);

  history = routeHistoryReducer(history, {
    type: "groupsRefreshed",
    groupIds: ["group-2"],
    replacementRoute,
  });

  assert.deepEqual(history.routes, [INITIAL_ROUTE_HISTORY.routes[0], { page: "search" }, { page: "group-chat", groupId: "group-2" }, replacementRoute]);
  assert.equal(history.index, 3);
  assert.equal(history.deletedGroupIds.has("group-1"), true);
});

test("a failed room refresh leaves group routes unchanged", () => {
  const history = routeHistoryReducer(INITIAL_ROUTE_HISTORY, {
    type: "navigate",
    route: { page: "group-chat", groupId: "group-1" },
  });

  assert.equal(routeHistoryReducer(history, { type: "groupsRefreshed", groupIds: null }), history);
});

test("a successful backend refresh preserves rooms when the gateway room list failed", () => {
  const loaded = sidebarDataReducer(INITIAL_SIDEBAR_DATA_STATE, {
    type: "loadSucceeded",
    projects: [],
    sessions: [],
    rooms: [{ id: "group-1", kind: "group", work_dir: "", created_at: "", participants: [] }],
  });
  const refreshed = sidebarDataReducer(loaded, { type: "loadSucceeded", projects: [], sessions: [] });

  assert.deepEqual(refreshed.rooms, loaded.rooms);
});

test("deletion errors prefer backend message or error fields", () => {
  assert.equal(chatDeletionErrorMessage(new Error('{"message":"Kayıt bulunamadı"}')), "Kayıt bulunamadı");
  assert.equal(chatDeletionErrorMessage(new Error('{"error":"Silinemedi"}')), "Silinemedi");
});
