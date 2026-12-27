import { ApiError, apiJson } from "@/lib/api";
import { midTurnCandidate, type MessageQueueAction, type MessageQueueState } from "@/lib/message-queue-state.mjs";

// The main chat hands the head of its queue to the running turn (N41): POST /v1/chat/turns/{id}/input. The
// gateway writes it to the turn's Claude process and the stream carries a user_message event once the model
// starts on it (chat-core turns that into a mid-turn user item). What the turn never started on comes back as an
// ordinary queued message when the turn ends, and is sent as a turn of its own the usual way.

export type TurnInputOutcome = "accepted" | "refused" | "gone" | "retry";

export type TurnInputPost = (path: string, body: unknown, target: string | undefined) => Promise<unknown>;

const defaultPost: TurnInputPost = (path, body, target) => apiJson("gateway", "POST", path, body, 15_000, undefined, target);

// One attempt. 202: written to the process. 409 (the turn takes no input, or not this message) and 400: refused,
// the message waits for a turn of its own. 404: the turn is unknown or over (also an older gateway without the
// endpoint). No answer or a server error: try again with the same id (the endpoint is idempotent).
export async function giveTurnInput(turnId: string, id: string, prompt: string, target: string | undefined,
  post: TurnInputPost = defaultPost): Promise<TurnInputOutcome> {
  try {
    await post(`/v1/chat/turns/${encodeURIComponent(turnId)}/input`, { client_message_id: id, prompt }, target);
    return "accepted";
  } catch (error) {
    const status = error instanceof ApiError ? error.status : 0;
    if (status === 404) return "gone";
    if (status === 409 || (status >= 400 && status < 500)) return "refused";
    return "retry";
  }
}

export const TURN_INPUT_RETRY_DELAYS_MS = [500, 1_000, 2_000];

export interface TurnInputFeed {
  turnId: string;
  target: string | undefined;
  getQueue: () => MessageQueueState;
  updateQueue: (action: MessageQueueAction) => void;
  // Still the same running turn, and the queue still the one being fed.
  stillRunning: () => boolean;
  post?: TurnInputPost;
  sleep?: (ms: number) => Promise<void>;
}

// Hands queued messages to the running turn in order until one cannot join it. Returns true when the turn should
// not be tried again (a refusal, an unknown turn, retries used up); false when there is simply nothing to hand
// over right now (empty, paused, a message with attachments at the front of what is left, or the turn ended).
export async function feedTurnInput(feed: TurnInputFeed): Promise<boolean> {
  const sleep = feed.sleep ?? ((ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms)));
  while (feed.stillRunning()) {
    const message = midTurnCandidate(feed.getQueue());
    if (!message) return false;
    feed.updateQueue({ type: "deliver", id: message.id, delivery: "sending" });
    let outcome = await giveTurnInput(feed.turnId, message.id, message.text, feed.target, feed.post);
    for (const delay of TURN_INPUT_RETRY_DELAYS_MS) {
      if (outcome !== "retry" || !feed.stillRunning()) break;
      await sleep(delay);
      // The turn may have ended (or the screen gone) while waiting: no post to a turn that is over.
      if (!feed.stillRunning()) break;
      outcome = await giveTurnInput(feed.turnId, message.id, message.text, feed.target, feed.post);
    }
    if (outcome === "accepted" && feed.stillRunning()) {
      // Removed from the queue once the transcript shows the model started on it.
      feed.updateQueue({ type: "deliver", id: message.id, delivery: "delivered" });
      continue;
    }
    // Refused, gone, out of retries, or the turn ended while the request was out: an ordinary queued message
    // again (a no-op if the model already started on it and it left the queue).
    feed.updateQueue({ type: "undeliver", ids: [message.id] });
    return outcome !== "accepted";
  }
  return false;
}

// Queued messages the model already started on: the transcript holds them as mid-turn user items, by the same id.
// The id alone decides, whatever the item's delivery mark says: a stop, a lost 202 or the turn ending right after the
// model took the message can clear the mark first, and the message must not then go out again as a turn of its own.
export function processedQueueIds(queue: MessageQueueState, midTurnIds: ReadonlySet<string>): string[] {
  return queue.items.filter((item) => midTurnIds.has(item.id)).map((item) => item.id);
}
