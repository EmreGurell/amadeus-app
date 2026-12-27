import assert from "node:assert/strict";
import test from "node:test";
import {
  applyLiveVoiceEvent,
  assistantReplyForDone,
  beginLiveVoiceReplyTracking,
  composerBorderBeamActive,
  createLiveVoiceState,
  createLiveVoiceScopeTracker,
  endLiveVoice,
  finishLiveVoiceReplyAttempt,
  interruptLiveReply,
  liveVoiceComposerMode,
  routeLiveUtterance,
  resolveLiveVoiceScope,
  selectLiveVoiceReplies,
  startLiveVoice,
  setLiveVoiceSession,
  shouldSpeakLiveReply,
} from "../src/lib/live-voice-state.mjs";

test("final spoken text follows the normal send or queue path", () => {
  assert.deepEqual(routeLiveUtterance({ utterance: "Sıradaki", canSend: true, canQueue: false }),
    { action: "send", text: "Sıradaki" });
  assert.deepEqual(routeLiveUtterance({ utterance: "Sıradaki", draft: "Birinci", canSend: false, canQueue: true }),
    { action: "queue", text: "Birinci\nSıradaki" });
});

test("utterances from an old live voice scope are not sent to the active chat", () => {
  assert.equal(routeLiveUtterance({
    utterance: "Eski sohbette söylenen söz",
    canSend: true,
    canQueue: false,
    sessionScopeKey: "session:old",
    activeScopeKey: "session:new",
  }), null);
});

test("draft promotion keeps the live voice in its conversation while real chat changes invalidate it", () => {
  const tracker = createLiveVoiceScopeTracker("draft:12");
  const sessionScope = resolveLiveVoiceScope(tracker, "draft:12", false);
  const firstUtterance = routeLiveUtterance({
    utterance: "İlk söz",
    canSend: true,
    canQueue: false,
    sessionScopeKey: sessionScope,
    activeScopeKey: sessionScope,
  });
  assert.deepEqual(firstUtterance, { action: "send", text: "İlk söz" });

  assert.equal(resolveLiveVoiceScope(tracker, "session:48", true), sessionScope);
  assert.equal(resolveLiveVoiceScope(tracker, "session:48", false), sessionScope);
  let state = setLiveVoiceSession(startLiveVoice(createLiveVoiceState()), "voice-a");
  state = applyLiveVoiceEvent(state, { sessionId: "voice-a", ready: true }, "voice-a");
  const replyTracking = beginLiveVoiceReplyTracking([]);
  const replies = selectLiveVoiceReplies(replyTracking, [
    { id: "user-a", kind: "user", text: "İlk söz" },
    { id: "text-a", kind: "text", text: "İlk cevap" },
    { id: "done-a", kind: "done" },
  ], { ready: state.status === "listening", readReplies: state.readReplies });
  assert.deepEqual(replies, [{ id: "done-a", text: "İlk cevap" }]);
  assert.equal(shouldSpeakLiveReply(state, replies[0].text, replies[0].id), true);

  const secondUtterance = routeLiveUtterance({
    utterance: "İkinci söz",
    canSend: false,
    canQueue: true,
    sessionScopeKey: sessionScope,
    activeScopeKey: tracker.scope,
  });
  assert.deepEqual(secondUtterance, { action: "queue", text: "İkinci söz" });

  const otherChatScope = resolveLiveVoiceScope(tracker, "session:73", false);
  assert.notEqual(otherChatScope, sessionScope);
  assert.equal(routeLiveUtterance({
    utterance: "Eski sohbette söylenen söz",
    canSend: true,
    canQueue: false,
    sessionScopeKey: sessionScope,
    activeScopeKey: otherChatScope,
  }), null);
  const newDraftScope = resolveLiveVoiceScope(tracker, "draft:13", false);
  assert.notEqual(newDraftScope, sessionScope);
});

test("starting live voice uses a cancellable composer mode until the session is active", () => {
  assert.equal(liveVoiceComposerMode({ status: "starting", pending: true, stopping: false }), "starting");
  assert.equal(liveVoiceComposerMode({ status: "starting", pending: false, stopping: false }), "starting");
  assert.equal(liveVoiceComposerMode({ status: "listening", pending: false, stopping: true }), "starting");
  assert.equal(liveVoiceComposerMode({ status: "listening", pending: false, stopping: false }), "active");
  assert.equal(liveVoiceComposerMode({ status: "idle", pending: false, stopping: false }), "idle");
});

test("composer border beam follows a running turn and yields to live voice", () => {
  assert.equal(composerBorderBeamActive({ turnActive: true }), true);
  assert.equal(composerBorderBeamActive({ turnActive: false }), false);
  assert.equal(composerBorderBeamActive({ turnActive: true, turnStopping: true }), false);
  assert.equal(composerBorderBeamActive({ turnActive: true, liveVoiceActive: true }), false);
});

test("done reply text is limited to the assistant response after the latest user message", () => {
  const items = [
    { id: "old-user", kind: "user", text: "Önce" },
    { id: "old-text", kind: "text", text: "Eski cevap" },
    { id: "user", kind: "user", text: "Şimdi" },
    { id: "first", kind: "text", text: "Yeni " },
    { id: "tool", kind: "tool" },
    { id: "second", kind: "text", text: "cevap." },
    { id: "done", kind: "done" },
  ];
  assert.equal(assistantReplyForDone(items, "done"), "Yeni cevap.");
});

test("voice start excludes prior done replies and flushes only the latest reply after ready", () => {
  const history = [
    { id: "old-user", kind: "user", text: "Önce" },
    { id: "old-text", kind: "text", text: "Canlı oturumdan önceki cevap" },
    { id: "old-done", kind: "done" },
  ];
  const tracking = beginLiveVoiceReplyTracking(history);
  const items = [
    ...history,
    { id: "first-user", kind: "user", text: "İlk" },
    { id: "first-text", kind: "text", text: "İlk cevap" },
    { id: "first-done", kind: "done" },
  ];

  assert.deepEqual(selectLiveVoiceReplies(tracking, items, { ready: false, readReplies: true }), []);
  items.push(
    { id: "last-user", kind: "user", text: "Son" },
    { id: "last-text", kind: "text", text: "Son cevap" },
    { id: "last-done", kind: "done" },
  );
  assert.deepEqual(selectLiveVoiceReplies(tracking, items, { ready: false, readReplies: true }), []);
  assert.equal(tracking.pendingReply.id, "last-done");
  assert.equal(tracking.discardedDoneIds.has("first-done"), true);

  const queued = selectLiveVoiceReplies(tracking, items, { ready: true, readReplies: true });
  assert.deepEqual(queued, [{ id: "last-done", text: "Son cevap" }]);
  assert.equal(tracking.queuedDoneIds.has("last-done"), false);
  finishLiveVoiceReplyAttempt(tracking, "last-done", true);
  assert.equal(tracking.queuedDoneIds.has("last-done"), true);
  assert.deepEqual(selectLiveVoiceReplies(tracking, items, { ready: true, readReplies: true }), []);
});

test("a starting live voice session cannot queue a reply before it is ready", () => {
  let state = setLiveVoiceSession(startLiveVoice(createLiveVoiceState()), "session-a");
  assert.equal(shouldSpeakLiveReply(state, "Cevap", "done-a"), false);
  state = applyLiveVoiceEvent(state, { sessionId: "session-a", ready: true }, "session-a");
  assert.equal(shouldSpeakLiveReply(state, "Cevap", "done-a"), true);
});

test("barge-in suppresses only the interrupted done turn", () => {
  let state = setLiveVoiceSession(createLiveVoiceState(), "session-a");
  state = applyLiveVoiceEvent(state, { sessionId: "session-a", ready: true }, "session-a");
  state = applyLiveVoiceEvent(state, { sessionId: "session-a", barge_in: true }, "session-a");
  state = interruptLiveReply(state, "done-a");
  assert.equal(shouldSpeakLiveReply(state, "Kesilen cevap", "done-a"), false);
  assert.equal(shouldSpeakLiveReply(state, "Sonraki cevap", "done-b"), true);
  assert.equal(shouldSpeakLiveReply(state, "Kesilen cevap", "done-a"), false);
});

test("live voice stays starting and quiet until the helper reports ready", () => {
  let state = setLiveVoiceSession(startLiveVoice(createLiveVoiceState()), "session-a");
  assert.equal(state.status, "starting");

  state = applyLiveVoiceEvent(state, { sessionId: "session-a", state: "installing" }, "session-a");
  assert.equal(state.status, "starting");
  assert.equal(state.installing, true);

  state = applyLiveVoiceEvent(state, {
    sessionId: "session-a",
    speech: "start",
    speaking: true,
    utterance_text: "Kurulum sırasında söylenen söz",
  }, "session-a");
  assert.equal(state.status, "starting");
  assert.equal(state.speaking, false);
  assert.equal(state.userSpeaking, false);

  state = applyLiveVoiceEvent(state, { sessionId: "session-a", ready: true }, "session-a");
  assert.equal(state.status, "listening");
  assert.equal(state.installing, false);
});

test("speaker preference suppresses reply playback", () => {
  const state = { ...setLiveVoiceSession(createLiveVoiceState(), "session-a"), readReplies: false };
  assert.equal(shouldSpeakLiveReply(state, "Cevap", "done-a"), false);
});

test("ended event for the active session clears live voice state", () => {
  const active = {
    ...setLiveVoiceSession(createLiveVoiceState(), "session-a"),
    status: "speaking",
    speaking: true,
    userSpeaking: true,
    levels: { mic: 0.8, speech: 0.6 },
    readReplies: false,
  };
  assert.equal(applyLiveVoiceEvent(active, { sessionId: "other", state: "ended" }, "session-a"), active);

  const ended = applyLiveVoiceEvent(active, { sessionId: "session-a", state: "ended" }, "session-a");
  assert.equal(ended.status, "idle");
  assert.equal(ended.sessionId, null);
  assert.deepEqual(ended.levels, { mic: 0, speech: 0 });
  assert.equal(ended.speaking, false);
  assert.equal(ended.userSpeaking, false);
  assert.equal(ended.readReplies, false);
  assert.equal(endLiveVoice(active).status, "idle");
});

test("dropped utterance events accumulate and remain visible after stop", () => {
  const active = setLiveVoiceSession(createLiveVoiceState(), "session-a");
  const once = applyLiveVoiceEvent(active, { sessionId: "session-a", dropped_utterances: 1 }, "session-a");
  const twice = applyLiveVoiceEvent(once, { sessionId: "session-a", dropped_utterances: 1 }, "session-a");
  assert.equal(twice.droppedUtterances, 2);
  assert.equal(endLiveVoice(twice, null, 3).droppedUtterances, 3);
  assert.equal(applyLiveVoiceEvent(twice, { sessionId: "other", dropped_utterances: 1 }, "session-a"), twice);
});
