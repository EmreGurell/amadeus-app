export interface LiveVoiceState {
  status: "idle" | "starting" | "listening" | "speaking";
  sessionId: string | null;
  speaking: boolean;
  userSpeaking: boolean;
  muted: boolean;
  readReplies: boolean;
  interruptedReplyId: string | null;
  levels: { mic: number; speech: number };
  fallback: boolean;
  installing: boolean;
  droppedUtterances: number;
  error: string | null;
}

export interface LiveVoiceScopeTracker {
  selection: string;
  scope: string;
  promotedSessionScopes: Map<string, string>;
}

export type LiveVoiceComposerMode = "idle" | "starting" | "active";

export interface LiveVoiceReply {
  id: string;
  text: string;
}

export interface LiveVoiceReplyTracking {
  active: boolean;
  ready: boolean;
  baselineDoneIds: Set<string>;
  discardedDoneIds: Set<string>;
  queuedDoneIds: Set<string>;
  inFlightDoneIds: Set<string>;
  pendingReply: LiveVoiceReply | null;
}

export function createLiveVoiceState(): LiveVoiceState;
export function liveVoiceComposerMode(state: Pick<LiveVoiceState, "status"> & { pending?: boolean; stopping?: boolean }): LiveVoiceComposerMode;
export function composerBorderBeamActive(state: { turnActive: boolean; turnStopping?: boolean; liveVoiceActive?: boolean }): boolean;
export function createLiveVoiceScopeTracker(selection: string): LiveVoiceScopeTracker;
export function resolveLiveVoiceScope(tracker: LiveVoiceScopeTracker, selection: string, sameConversationTransition: boolean): string;
export function startLiveVoice(state: LiveVoiceState): LiveVoiceState;
export function setLiveVoiceSession(state: LiveVoiceState, sessionId: string): LiveVoiceState;
export function endLiveVoice(state: LiveVoiceState, error?: string | null, droppedUtterances?: number): LiveVoiceState;
export function applyLiveVoiceEvent(state: LiveVoiceState, event: unknown, expectedSessionId: string): LiveVoiceState;
export function setLiveVoiceMuted(state: LiveVoiceState, muted: boolean): LiveVoiceState;
export function setLiveVoiceReadReplies(state: LiveVoiceState, readReplies: boolean): LiveVoiceState;
export function interruptLiveReply(state: LiveVoiceState, replyId: string | null): LiveVoiceState;
export function shouldSpeakLiveReply(state: LiveVoiceState, text: string, replyId: string): boolean;
export function beginLiveVoiceReplyTracking(items: Array<{ id: string; kind: string; text?: string }>): LiveVoiceReplyTracking;
export function endLiveVoiceReplyTracking(tracking: LiveVoiceReplyTracking): void;
export function selectLiveVoiceReplies(tracking: LiveVoiceReplyTracking,
  items: Array<{ id: string; kind: string; text?: string }>, options: { ready: boolean; readReplies: boolean }): LiveVoiceReply[];
export function finishLiveVoiceReplyAttempt(tracking: LiveVoiceReplyTracking, replyId: string, queued: boolean): void;
export function routeLiveUtterance(input: { utterance: string; draft?: string; canSend: boolean; canQueue: boolean;
  sessionScopeKey?: string; activeScopeKey?: string }):
  { action: "queue" | "send" | "draft"; text: string } | null;
export function assistantReplyForDone(items: Array<{ id: string; kind: string; text?: string }>, doneId: string): string;
