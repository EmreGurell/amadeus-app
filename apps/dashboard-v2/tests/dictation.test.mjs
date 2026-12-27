import assert from "node:assert/strict";
import test from "node:test";
import {
  appendLevelSample,
  canDispatchDictation,
  canSendFinishedDictation,
  canFinishDictationAndSend,
  canSendDictationText,
  canSendDictationResult,
  canUseChatDictation,
  cancelTranscript,
  createTranscriptState,
  dictationBlocksComposerSubmission,
  initialVoiceDictationSupport,
  matchesDictationSession,
  resolveDictationDispatch,
  transcriptText,
  updateTranscript,
} from "../src/lib/dictation-state.mjs";

test("voice dictation starts hidden outside Tauri and awaits native support inside Tauri", () => {
  assert.equal(initialVoiceDictationSupport(false), false);
  assert.equal(initialVoiceDictationSupport(true), null);
});

test("dictation keeps the existing draft and replaces live partial text", () => {
  const initial = createTranscriptState("Önceki taslak");
  const partial = updateTranscript(initial, "yeni kelime", false);

  assert.equal(partial.text, "Önceki taslak yeni kelime");
  assert.equal(updateTranscript(partial.state, "yeni kelimeler", false).text,
    "Önceki taslak yeni kelimeler");
});

test("final dictation text stays committed as later speech arrives", () => {
  const initial = createTranscriptState("Hazır metin");
  const committed = updateTranscript(initial, "birinci bölüm", true);
  const partial = updateTranscript(committed.state, "ikinci bölüm", false);

  assert.equal(partial.text, "Hazır metin birinci bölüm ikinci bölüm");
  assert.equal(transcriptText(partial.state), partial.text);
});

test("cancel restores only the text that existed before dictation", () => {
  const state = updateTranscript(createTranscriptState("Taslak"), "geçici söz", false).state;

  assert.equal(cancelTranscript(state), "Taslak");
});

test("dictation send is enabled only when the final text has content", () => {
  assert.equal(canSendDictationText("  "), false);
  assert.equal(canSendDictationText(" Gönder "), true);
});

test("Whisper can finish and send while the draft is still empty", () => {
  const emptyDraft = createTranscriptState("");

  assert.equal(canSendDictationText(emptyDraft.originalText), false);
  assert.equal(canFinishDictationAndSend(true, false, false, false), true);
});

test("empty or incomplete finished dictation is not sent", () => {
  assert.equal(canSendDictationResult("  ", false), false);
  assert.equal(canSendDictationResult("Son metin", true), false);
  assert.equal(canSendDictationResult(" Son metin ", false), true);
});

test("dictation dispatch requires nonempty returned text and current send readiness", () => {
  assert.equal(canDispatchDictation("  ", true), false);
  assert.equal(canDispatchDictation("Dikte metni", false), false);
  assert.equal(canDispatchDictation("  Dikte metni  ", true), true);
});

test("dictation dispatch uses current chat readiness to queue or send the finished text", () => {
  assert.equal(resolveDictationDispatch("Dikte metni", { canSend: false, canQueue: true }), "queue");
  assert.equal(resolveDictationDispatch("Dikte metni", { canSend: true, canQueue: false }), "send");
  assert.equal(resolveDictationDispatch("Dikte metni", { canSend: false, canQueue: false }), null);
});

test("chat dictation is available whenever sending or queuing is available", () => {
  assert.equal(canUseChatDictation(false, true), true);
  assert.equal(canUseChatDictation(true, false), true);
  assert.equal(canUseChatDictation(false, false), false);
});

test("empty or incomplete dictation never enters the chat queue", () => {
  assert.equal(resolveDictationDispatch("  ", { canSend: false, canQueue: true }), null);
  assert.equal(resolveDictationDispatch("Dikte metni", {
    canSend: false,
    canQueue: true,
    incomplete: true,
  }), null);
});

test("dictation finish-and-send preserves active, disabled, send, and finishing locks", () => {
  assert.equal(canFinishDictationAndSend(false, false, false, false), false);
  assert.equal(canFinishDictationAndSend(true, true, false, false), false);
  assert.equal(canFinishDictationAndSend(true, false, true, false), false);
  assert.equal(canFinishDictationAndSend(true, false, false, true), false);
});

test("normal composer submission is blocked while dictation is pending, active, or finishing", () => {
  assert.equal(dictationBlocksComposerSubmission(true, false, false), true);
  assert.equal(dictationBlocksComposerSubmission(false, true, false), true);
  assert.equal(dictationBlocksComposerSubmission(false, false, true), true);
  assert.equal(dictationBlocksComposerSubmission(false, false, false), false);
});

test("level samples stay normalized in a fixed rolling window", () => {
  const first = appendLevelSample([], 0.42, 3);
  const second = appendLevelSample(first, 2, 3);

  assert.deepEqual(first, [0, 0, 0.42]);
  assert.deepEqual(second, [0, 0.42, 1]);
  assert.equal(appendLevelSample(second, -1, 3).at(-1), 0);
});

test("events from an older dictation session are rejected", () => {
  assert.equal(matchesDictationSession({ sessionId: "new" }, "new"), true);
  assert.equal(matchesDictationSession({ sessionId: "old" }, "new"), false);
  assert.equal(matchesDictationSession({ sessionId: "new" }, null), false);
});

test("dictation send requires the same completed session and generation", () => {
  const finished = { sessionId: "session-7", generation: 12 };

  assert.equal(canSendFinishedDictation(finished, 12, finished), true);
  assert.equal(canSendFinishedDictation(finished, 13, finished), false);
  assert.equal(canSendFinishedDictation(finished, 12, { sessionId: "session-8", generation: 12 }), false);
  assert.equal(canSendFinishedDictation(finished, 12, null), false);
  assert.equal(canSendFinishedDictation({ ...finished, incomplete: true }, 12, finished), false);
});
