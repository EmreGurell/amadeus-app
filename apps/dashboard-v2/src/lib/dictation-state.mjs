export const DICTATION_LEVEL_WINDOW_SIZE = 37;

export function initialVoiceDictationSupport(isTauriRuntime) {
  return isTauriRuntime ? null : false;
}

export function createTranscriptState(originalText) {
  return { originalText, committedText: "", partialText: "" };
}

export function updateTranscript(state, recognizedText, isFinal) {
  const nextState = isFinal
    ? {
        ...state,
        committedText: appendTranscriptText(state.committedText, recognizedText),
        partialText: "",
      }
    : { ...state, partialText: recognizedText };
  return { state: nextState, text: transcriptText(nextState) };
}

export function transcriptText(state) {
  return appendTranscriptText(
    state.originalText,
    appendTranscriptText(state.committedText, state.partialText),
  );
}

export function cancelTranscript(state) {
  return state.originalText;
}

export function canSendDictationText(text) {
  return Boolean(text.trim());
}

export function canFinishDictationAndSend(active, disabled, sendDisabled, finishing) {
  return active && !disabled && !sendDisabled && !finishing;
}

export function canSendDictationResult(text, incomplete) {
  return incomplete !== true && canSendDictationText(text);
}

export function canDispatchDictation(text, sendReady) {
  return Boolean(sendReady) && canSendDictationText(text);
}

export function canUseChatDictation(canSend, canQueue) {
  return Boolean(canSend || canQueue);
}

export function resolveDictationDispatch(text, { canSend, canQueue, incomplete = false }) {
  if (!canSendDictationResult(text, incomplete)) return null;
  if (canQueue) return "queue";
  if (canSend) return "send";
  return null;
}

export function dictationBlocksComposerSubmission(pending, active, finishing) {
  return pending || active || finishing;
}

export function appendLevelSample(window, sample, windowSize = DICTATION_LEVEL_WINDOW_SIZE) {
  const normalized = Math.min(1, Math.max(0, Number.isFinite(sample) ? sample : 0));
  const next = [...window, normalized].slice(-windowSize);
  return next.length < windowSize
    ? [...Array(windowSize - next.length).fill(0), ...next]
    : next;
}

export function matchesDictationSession(payload, expectedSessionId) {
  return expectedSessionId !== null && payload.sessionId === expectedSessionId;
}

export function canSendFinishedDictation(finished, currentGeneration, completedSession) {
  return Boolean(
    finished
    && finished.incomplete !== true
    && completedSession
    && finished.sessionId === completedSession.sessionId
    && finished.generation === currentGeneration
    && completedSession.generation === currentGeneration,
  );
}

function appendTranscriptText(prefix, addition) {
  if (!addition) return prefix;
  if (!prefix || /\s$/.test(prefix) || /^\s/.test(addition)) return `${prefix}${addition}`;
  return `${prefix} ${addition}`;
}
