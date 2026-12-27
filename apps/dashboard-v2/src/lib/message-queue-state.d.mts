import type { AttachmentMetadata } from "./attachment-state.mjs";

export type QueuedMessageDelivery = "sending" | "delivered";
export interface QueuedMessage {
  id: string; text: string; attachments?: AttachmentMetadata[]; skill_ids?: string[];
  // Handed to the running turn (N41); see message-queue-state.mjs.
  delivery?: QueuedMessageDelivery;
}
export interface MessageQueueState { items: QueuedMessage[]; paused: boolean }
export type MessageQueueAction =
  | { type: "enqueue" | "restore"; message: QueuedMessage }
  | { type: "remove"; id: string }
  | { type: "deliver"; id: string; delivery: QueuedMessageDelivery }
  | { type: "undeliver"; ids?: string[] }
  | { type: "pause" | "resume" };
export function messageQueueReducer(state: MessageQueueState, action: MessageQueueAction): MessageQueueState;
export function midTurnCandidate(state: MessageQueueState): QueuedMessage | null;
export function queueHeadDelivered(state: MessageQueueState): boolean;
