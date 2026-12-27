export const DICTATION_LEVEL_WINDOW_SIZE: 37;

export function initialVoiceDictationSupport(isTauriRuntime: boolean): boolean | null;

export interface TranscriptState {
  originalText: string;
  committedText: string;
  partialText: string;
}

export interface DictationSessionToken {
  sessionId: string;
  generation: number;
}

export function createTranscriptState(originalText: string): TranscriptState;
export function updateTranscript(
  state: TranscriptState,
  recognizedText: string,
  isFinal: boolean,
): { state: TranscriptState; text: string };
export function transcriptText(state: TranscriptState): string;
export function cancelTranscript(state: TranscriptState): string;
export function canSendDictationText(text: string): boolean;
export function canDispatchDictation(text: string, sendReady: boolean): boolean;
export function canUseChatDictation(canSend: boolean, canQueue: boolean): boolean;
export function resolveDictationDispatch(
  text: string,
  readiness: { canSend: boolean; canQueue: boolean; incomplete?: boolean },
): "queue" | "send" | null;
export function canFinishDictationAndSend(
  active: boolean,
  disabled: boolean,
  sendDisabled: boolean,
  finishing: boolean,
): boolean;
export function canSendDictationResult(text: string, incomplete?: boolean): boolean;
export function dictationBlocksComposerSubmission(
  pending: boolean,
  active: boolean,
  finishing: boolean,
): boolean;
export function appendLevelSample(window: number[], sample: number, windowSize?: number): number[];
export function matchesDictationSession(
  payload: { sessionId?: string },
  expectedSessionId: string | null,
): boolean;
export function canSendFinishedDictation(
  finished: (DictationSessionToken & { incomplete?: boolean }) | null,
  currentGeneration: number,
  completedSession: DictationSessionToken | null,
): boolean;
