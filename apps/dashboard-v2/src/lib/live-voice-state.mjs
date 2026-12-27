export function createLiveVoiceState() {
  return {
    status: "idle",
    sessionId: null,
    speaking: false,
    userSpeaking: false,
    muted: false,
    readReplies: true,
    interruptedReplyId: null,
    levels: { mic: 0, speech: 0 },
    fallback: false,
    installing: false,
    droppedUtterances: 0,
    error: null,
  };
}

export function liveVoiceComposerMode({ status, pending = false, stopping = false }) {
  if (pending || status === "starting" || stopping) return "starting";
  if (status === "listening" || status === "speaking") return "active";
  return "idle";
}

export function composerBorderBeamActive({ turnActive, turnStopping = false, liveVoiceActive = false }) {
  return Boolean(turnActive && !turnStopping && !liveVoiceActive);
}

export function createLiveVoiceScopeTracker(selection) {
  return { selection, scope: selection, promotedSessionScopes: new Map() };
}

export function resolveLiveVoiceScope(tracker, selection, sameConversationTransition) {
  if (tracker.selection !== selection) {
    if (sameConversationTransition && tracker.selection.startsWith("draft:") && selection.startsWith("session:")) {
      tracker.promotedSessionScopes.set(selection, tracker.scope);
    }
    tracker.selection = selection;
  }
  tracker.scope = tracker.promotedSessionScopes.get(selection) ?? selection;
  return tracker.scope;
}

export function startLiveVoice(state) {
  return { ...createLiveVoiceState(), status: "starting", readReplies: state.readReplies };
}

export function setLiveVoiceSession(state, sessionId) {
  return { ...state, status: "starting", sessionId, error: null };
}

export function endLiveVoice(state, error = null, droppedUtterances = state.droppedUtterances) {
  return { ...createLiveVoiceState(), readReplies: state.readReplies, droppedUtterances, error };
}

export function applyLiveVoiceEvent(state, event, expectedSessionId) {
  if (!event || event.sessionId !== expectedSessionId || state.sessionId !== expectedSessionId) return state;
  if (typeof event.error === "string" && event.error.trim()) return endLiveVoice(state, event.error);
  if (event.state === "ended") return endLiveVoice(state);
  let next = state;
  if (event.state === "installing") next = { ...next, installing: true };
  if (event.ready === true) next = { ...next, status: "listening", installing: false };
  const canActivate = next.status !== "starting";
  if (event.fallback === true) next = { ...next, fallback: true };
  if (canActivate && event.speech === "start") next = { ...next, userSpeaking: true };
  if (event.speech === "end" || event.state === "transcribing") next = { ...next, userSpeaking: false };
  if (canActivate && typeof event.speaking === "boolean") {
    next = { ...next, speaking: event.speaking, status: event.speaking ? "speaking" : "listening" };
  }
  if (canActivate && event.barge_in === true) next = { ...next, speaking: false, status: "listening" };
  if (Number.isSafeInteger(event.dropped_utterances) && event.dropped_utterances > 0) {
    next = { ...next, droppedUtterances: next.droppedUtterances + event.dropped_utterances };
  }
  if (event.source === "mic" || event.source === "speech") {
    const level = Number.isFinite(event.level) ? Math.min(1, Math.max(0, event.level)) : 0;
    next = { ...next, levels: { ...next.levels, [event.source]: level } };
  }
  if (canActivate && typeof event.utterance_text === "string") next = { ...next, userSpeaking: false };
  return next;
}

export function setLiveVoiceMuted(state, muted) {
  return { ...state, muted: Boolean(muted), userSpeaking: false };
}

export function setLiveVoiceReadReplies(state, readReplies) {
  return { ...state, readReplies: Boolean(readReplies) };
}

export function interruptLiveReply(state, replyId) {
  return replyId ? { ...state, interruptedReplyId: replyId } : state;
}

export function shouldSpeakLiveReply(state, text, replyId) {
  const ready = state.status === "listening" || state.status === "speaking";
  return Boolean(ready && state.readReplies && state.interruptedReplyId !== replyId && text.trim());
}

export function beginLiveVoiceReplyTracking(items) {
  return {
    active: true,
    ready: false,
    baselineDoneIds: new Set(items.filter((item) => item.kind === "done").map((item) => item.id)),
    discardedDoneIds: new Set(),
    queuedDoneIds: new Set(),
    inFlightDoneIds: new Set(),
    pendingReply: null,
  };
}

export function endLiveVoiceReplyTracking(tracking) {
  tracking.active = false;
  tracking.pendingReply = null;
}

export function selectLiveVoiceReplies(tracking, items, { ready, readReplies }) {
  if (!tracking.active) return [];
  const candidates = [];
  for (const item of items) {
    if (item.kind !== "done" || tracking.baselineDoneIds.has(item.id) || tracking.discardedDoneIds.has(item.id)
      || tracking.queuedDoneIds.has(item.id) || tracking.inFlightDoneIds.has(item.id)) continue;
    const text = assistantReplyForDone(items, item.id);
    if (!text) {
      tracking.discardedDoneIds.add(item.id);
      continue;
    }
    candidates.push({ id: item.id, text });
  }

  const retainLatest = (replies) => {
    const previous = tracking.pendingReply;
    const latest = replies.at(-1) ?? previous;
    for (const reply of [...(previous ? [previous] : []), ...replies]) {
      if (latest && reply.id !== latest.id) tracking.discardedDoneIds.add(reply.id);
    }
    tracking.pendingReply = latest;
    return latest;
  };

  if (!ready) {
    retainLatest(candidates);
    return [];
  }
  if (!tracking.ready) {
    tracking.ready = true;
    const latest = retainLatest(candidates);
    if (!readReplies || !latest) return [];
    tracking.pendingReply = null;
    tracking.inFlightDoneIds.add(latest.id);
    return [latest];
  }
  if (!readReplies) {
    retainLatest(candidates);
    return [];
  }
  if (tracking.pendingReply) {
    const latest = retainLatest(candidates);
    if (!latest) return [];
    tracking.pendingReply = null;
    tracking.inFlightDoneIds.add(latest.id);
    return [latest];
  }
  for (const reply of candidates) tracking.inFlightDoneIds.add(reply.id);
  return candidates;
}

export function finishLiveVoiceReplyAttempt(tracking, replyId, queued) {
  tracking.inFlightDoneIds.delete(replyId);
  if (queued) tracking.queuedDoneIds.add(replyId);
  else tracking.discardedDoneIds.add(replyId);
}

export function routeLiveUtterance({ utterance, draft = "", canSend, canQueue, sessionScopeKey, activeScopeKey }) {
  if (sessionScopeKey !== undefined && sessionScopeKey !== activeScopeKey) return null;
  const text = [draft.trim(), utterance.trim()].filter(Boolean).join("\n");
  if (!text) return null;
  if (canQueue) return { action: "queue", text };
  if (canSend) return { action: "send", text };
  return { action: "draft", text };
}

export function assistantReplyForDone(items, doneId) {
  const doneIndex = items.findIndex((item) => item.id === doneId && item.kind === "done");
  if (doneIndex < 0) return "";
  let lastUserIndex = -1;
  for (let index = doneIndex - 1; index >= 0; index -= 1) {
    // A mid-turn user message (N41) is part of the turn's reply span, not its start.
    if (items[index].kind === "user" && items[index].input?.mid_turn !== true) { lastUserIndex = index; break; }
  }
  return items.slice(lastUserIndex + 1, doneIndex)
    .filter((item) => item.kind === "text")
    .map((item) => item.text ?? "")
    .join("")
    .trim();
}
