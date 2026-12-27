import { isMidTurnUser, type TranscriptItem, type TranscriptState, type WireItem } from "@/lib/transcript";

export interface TurnCheckpoint {
  id: string; seq: number; settled: boolean; sessionId?: string;
  pendingApprovals?: { index: number; item: TranscriptItem }[];
}

// The existing JSON input column commits the cursor atomically with the transcript.
// A separate localStorage cursor could get ahead of a failed message write.
// `priorIds` is set for a turn that adds no user message (a compaction): the ids the chat had before it started.
// Such a turn anchors only on an item of its own, never on an earlier turn's user message or first item (the
// saver would rewrite from there); with no item of its own yet, the state is returned unchanged until one exists.
export function checkpointTurn(state: TranscriptState, checkpoint: TurnCheckpoint,
  priorIds?: ReadonlySet<string>): TranscriptState {
  const existing = state.items.find((item) => readTurnCheckpoint(item.input)?.id === checkpoint.id);
  const own = state.items.find((item) => item.id.startsWith(`turn:${checkpoint.id}:`));
  let anchor: TranscriptItem | undefined;
  if (priorIds) {
    anchor = existing ?? own ?? state.items.find((item) => !priorIds.has(item.id) && !readTurnCheckpoint(item.input));
  } else {
    // A mid-turn user message (N41) is inside the turn, never its opener.
    const user = [...state.items].reverse().find((item) => (item.kind === "user" && !isMidTurnUser(item)) || item.kind === "room_update");
    anchor = existing ?? (readTurnCheckpoint(user?.input) ? undefined : user)
      ?? own ?? state.items.find((item) => !readTurnCheckpoint(item.input));
  }
  if (!anchor) return state;
  // toWire omits live approval cards. Keep unresolved cards with the cursor so
  // replay after that cursor cannot strand a turn waiting for a human decision.
  const pendingApprovals = state.items.flatMap((item, index) => item.kind === "approval" && !item.decision
    ? [{ index, item }] : []);
  const input = typeof anchor.input === "object" && anchor.input !== null ? anchor.input : {};
  return { ...state, items: state.items.map((item) => item === anchor
    ? { ...item, input: { ...input, _amadeusTurn: { ...checkpoint, pendingApprovals } } } : item) };
}

export function readTurnCheckpoint(input: unknown): TurnCheckpoint | undefined {
  const value = (input as { _amadeusTurn?: TurnCheckpoint } | null)?._amadeusTurn;
  if (value && typeof value.id === "string" && Number.isSafeInteger(value.seq) && value.seq >= 0
    && typeof value.settled === "boolean") return value;
}

export function persistedTurn(items: WireItem[], turnId: string): TurnCheckpoint {
  const checkpoint = items.map((item) => readTurnCheckpoint(item.input)).find((value) => value?.id === turnId);
  if (checkpoint) return checkpoint;
  // Phase 2 already used stable event ids. Its terminal results need only an ack.
  const terminal = items.find((item) => item.kind === "done" && item.id?.startsWith(`turn:${turnId}:`));
  return { id: turnId, seq: terminal ? Number(terminal.id!.split(":").at(-1)) || 0 : 0, settled: !!terminal };
}
