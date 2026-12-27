import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ChatMessages } from "@/components/app/chat-messages";
import { MessageQueue } from "@/components/app/message-queue";
import { groupTranscriptItems } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { ApiError } from "@/lib/api";
import { checkpointTurn, persistedTurn, readTurnCheckpoint } from "@/lib/chat-turn-checkpoint";
import { feedTurnInput, giveTurnInput, processedQueueIds, TURN_INPUT_RETRY_DELAYS_MS, type TurnInputPost } from "@/lib/chat-turn-input";
import { projectJournalRows } from "@/lib/chat-journal-read";
import { rememberLoadedMessages, saveMessages, type MessageSender, type SavedTranscripts } from "@/lib/chat-message-store";
import { messageQueueReducer, type MessageQueueAction, type MessageQueueState } from "@/lib/message-queue-state.mjs";
import { findActiveUsageLimit } from "@/lib/usage-limit";
import { emptyTranscript, isMidTurnUser, toWire, transcriptReducer, type StreamEvent, type TranscriptItem, type TranscriptState, type WireItem } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

// N41: a queued message handed to the running main chat turn.

const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

// A turn whose model read "ek" between its tool and its answer.
function midTurnTranscript(): TranscriptState {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "ilk iş" });
  state = event(state, "turn:t1:1", { type: "tool_use", tool: "Bash", call_id: "c1", input: { command: "sleep 15" } });
  state = event(state, "turn:t1:2", { type: "tool_result", tool: "Bash", call_id: "c1", output: "" });
  state = event(state, "turn:t1:3", { type: "user_message", delta: "ek", input_id: "q1" });
  state = event(state, "turn:t1:4", { type: "text", delta: "ikisi de tamam" });
  return state;
}

describe("transcript", () => {
  it("keeps a mid-turn user item inside its turn", () => {
    const state = event(midTurnTranscript(), "turn:t1:5", { type: "done", input_tokens: 1, output_tokens: 1 });
    const turns = groupTranscriptItems(state.items);
    expect(turns).toHaveLength(1);
    expect(turns[0].user?.id).toBe("m1");
    expect(turns[0].items.map((item) => item.id)).toEqual(["turn:t1:1", "q1", "turn:t1:4", "turn:t1:5"]);
  });

  it("anchors the turn checkpoint on the turn's opener, not on the mid-turn message", () => {
    const state = midTurnTranscript();
    const checkpointed = checkpointTurn(state, { id: "t1", seq: 4, settled: false });
    expect(readTurnCheckpoint(checkpointed.items[0].input)?.seq).toBe(4);
    const mid = checkpointed.items.find((item) => item.id === "q1");
    expect(readTurnCheckpoint(mid?.input)).toBeUndefined();
    expect(isMidTurnUser(mid)).toBe(true);
    // A later checkpoint of the same turn updates the same anchor.
    const later = checkpointTurn(checkpointed, { id: "t1", seq: 5, settled: true });
    expect(readTurnCheckpoint(later.items[0].input)?.seq).toBe(5);
    expect(persistedTurn(toWire(later.items), "t1")).toMatchObject({ seq: 5, settled: true });
  });

  it("adds the message once when a recovery replays the turn's log", () => {
    let state = midTurnTranscript();
    // A cursorless recovery drops the turn's stream items and replays them from the start.
    state = { ...state, items: state.items.filter((item) => !item.id.startsWith("turn:t1:")) };
    state = event(state, "turn:t1:1", { type: "tool_use", tool: "Bash", call_id: "c1" });
    state = event(state, "turn:t1:3", { type: "user_message", delta: "ek", input_id: "q1" });
    expect(state.items.filter((item) => item.id === "q1")).toHaveLength(1);
  });

  it("takes the turn's opener, not a mid-turn message, as the message a usage limit failed", () => {
    const state = event(midTurnTranscript(), "turn:t1:5", { type: "error", message: "You've hit your usage limit · resets 5pm" });
    const limit = findActiveUsageLimit(state.items);
    expect(limit?.user?.id).toBe("m1");
  });

  it("reads a mid-turn journal row as a mid-turn user item with the client's id", () => {
    let seq = 0;
    const row = (kind: string, extra: Record<string, unknown>) => ({ session_id: "chat-1", fence: 1, ts: 0, epoch: 1, seq: ++seq, kind, ...extra });
    const items = projectJournalRows([
      row("user_message", { client_message_id: "m1", turn_id: "t1", data: { text: "ilk iş" } }),
      row("item", { item_id: "turn:t1:1", revision: 1, turn_id: "t1", data: { type: "text", status: "completed", text: "önce" } }),
      row("user_message", { turn_id: "t1", data: { text: "ek", mid_turn: true, input_id: "q1" } }),
      row("item", { item_id: "turn:t1:2", revision: 1, turn_id: "t1", data: { type: "text", status: "completed", text: "sonra" } }),
    ]);
    expect(items.map((item) => [item.id, item.kind])).toEqual([["m1", "user"], ["turn:t1:1", "text"], ["q1", "user"], ["turn:t1:2", "text"]]);
    expect(items[2].input).toEqual({ mid_turn: true });
    expect(items[0].input).toBeNull();
  });
});

describe("saving", () => {
  class Conflict extends Error {}
  function backend() {
    let stored: WireItem[] = [];
    let lastId: number | null = null;
    let nextId = 1;
    const patches: Array<{ from_seq: number; expected_count: number; items: WireItem[] }> = [];
    const send = vi.fn<MessageSender>(async (method, _path, body) => {
      if (method === "GET") return { items: [...stored], count: stored.length, last_id: lastId };
      if (method === "PUT") stored = [...(body as WireItem[])];
      else {
        const patch = body as { from_seq: number; expected_count: number; expected_last_id: number | null; items: WireItem[] };
        if (patch.expected_count !== stored.length || patch.expected_last_id !== lastId) throw new Conflict("409");
        patches.push(patch);
        stored = [...stored.slice(0, patch.from_seq), ...patch.items];
      }
      lastId = stored.length ? nextId++ : null;
      return { count: stored.length, last_id: lastId };
    });
    return { send, patches, rows: () => stored };
  }

  it("writes a mid-turn message as an append: earlier rows are never rewritten", async () => {
    const server = backend();
    const saved: SavedTranscripts = new Map();
    rememberLoadedMessages(saved, 7, []);
    const save = (state: TranscriptState) => saveMessages({ sessionId: 7, messages: toWire(state.items), saved, send: server.send,
      isConflict: (error) => error instanceof Conflict });
    let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "ilk iş" });
    state = event(state, "turn:t1:1", { type: "text", delta: "önce" });
    await save(state);
    state = event(state, "turn:t1:2", { type: "user_message", delta: "ek", input_id: "q1" });
    state = event(state, "turn:t1:3", { type: "text", delta: "sonra" });
    await save(state);
    state = event(state, "turn:t1:4", { type: "done" });
    await save(state);
    expect(server.patches.map((patch) => patch.from_seq)).toEqual([0, 2, 4]);
    expect(server.patches[1].items.map((item) => item.id)).toEqual(["q1", "turn:t1:3"]);
    expect(server.rows().map((item) => item.id)).toEqual(["m1", "turn:t1:1", "q1", "turn:t1:3", "turn:t1:4"]);
    expect(server.rows()[2].input).toEqual({ mid_turn: true });
  });
});

let root: Root | undefined;
let container: HTMLDivElement;
afterEach(async () => { if (root) await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });

function render(node: ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(node));
}

describe("view", () => {
  const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;

  it("shows the mid-turn message as a user bubble inside the turn, without edit, branch or retry", () => {
    const items: TranscriptItem[] = event(midTurnTranscript(), "turn:t1:5", { type: "done", input_tokens: 1, output_tokens: 1 }).items;
    render(<ChatMessages items={items} loading={false} sending={false} approvalPending={[]}
      assistant={{ label: "Claude" }} canRetry canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()}
      onForkEdit={vi.fn()} onForkBranch={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
      deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />);
    const bubble = container.querySelector("[data-mid-turn-user]");
    expect(bubble?.textContent).toBe("ek");
    // One turn: one set of actions, for the turn's opener only.
    expect(container.querySelectorAll('[aria-label="Düzenle ve yeniden gönder"]')).toHaveLength(1);
    expect(container.querySelectorAll('[aria-label="Buradan dallan"]')).toHaveLength(1);
    expect(container.querySelectorAll('[aria-label="Yeniden dene"]')).toHaveLength(1);
    expect(container.querySelectorAll("[data-rail-turn]")).toHaveLength(1);
    // Inside the turn, before the answer that follows it.
    const text = container.textContent ?? "";
    expect(text.indexOf("ek")).toBeLessThan(text.indexOf("ikisi de tamam"));
  });

  it("labels a handed-over queued message and offers no removal for it", () => {
    const onRemove = vi.fn();
    render(<MessageQueue state={{ paused: false, items: [
      { id: "q1", text: "ek", delivery: "delivered" }, { id: "q2", text: "gidiyor", delivery: "sending" }, { id: "q3", text: "bekliyor" },
    ] }} onRemove={onRemove} onSendNext={vi.fn()} sendNextDisabled={false} />);
    expect(container.textContent).toContain("Tura iletildi");
    expect(container.textContent).toContain("İletiliyor…");
    expect(container.querySelectorAll('[aria-label="Kuyruktan kaldır"]')).toHaveLength(1);
  });
});

describe("handing queued messages to the running turn", () => {
  const status = (code: number) => new ApiError(code, "x");
  const queue = (...items: MessageQueueState["items"]): MessageQueueState => ({ items, paused: false });

  it("maps the endpoint's answers", async () => {
    const answer = (result: unknown) => giveTurnInput("t1", "q1", "ek", undefined, async () => {
      if (result instanceof Error) throw result;
      return result;
    });
    expect(await answer({ status: "accepted" })).toBe("accepted");
    expect(await answer(status(409))).toBe("refused");
    expect(await answer(status(400))).toBe("refused");
    expect(await answer(status(404))).toBe("gone");
    expect(await answer(status(0))).toBe("retry");
    expect(await answer(status(502))).toBe("retry");
  });

  function feed(initial: MessageQueueState, post: TurnInputPost, running = () => true) {
    let state = initial;
    const actions: MessageQueueAction[] = [];
    const done = feedTurnInput({
      turnId: "turn-1", target: undefined, post, sleep: async () => undefined, stillRunning: running,
      getQueue: () => state,
      updateQueue: (action) => { actions.push(action); state = messageQueueReducer(state, action); },
    });
    return { done, state: () => state, actions };
  }

  it("hands messages over in order and marks them handed over", async () => {
    const posted: unknown[] = [];
    const run = feed(queue({ id: "q1", text: "bir" }, { id: "q2", text: "iki" }), async (path, body) => { posted.push([path, body]); });
    expect(await run.done).toBe(false);
    expect(posted).toEqual([
      ["/v1/chat/turns/turn-1/input", { client_message_id: "q1", prompt: "bir" }],
      ["/v1/chat/turns/turn-1/input", { client_message_id: "q2", prompt: "iki" }],
    ]);
    expect(run.state().items.map((item) => item.delivery)).toEqual(["delivered", "delivered"]);
  });

  it("stops at a refusal and does not try what is behind it", async () => {
    const posted: string[] = [];
    const run = feed(queue({ id: "q1", text: "/cost" }, { id: "q2", text: "iki" }), async (_path, body) => {
      posted.push((body as { client_message_id: string }).client_message_id);
      throw status(409);
    });
    expect(await run.done).toBe(true);
    expect(posted).toEqual(["q1"]);
    expect(run.state().items.every((item) => !item.delivery)).toBe(true);
  });

  it("leaves the message queued on an unknown turn", async () => {
    const run = feed(queue({ id: "q1", text: "bir" }), async () => { throw status(404); });
    expect(await run.done).toBe(true);
    expect(run.state().items).toEqual([{ id: "q1", text: "bir" }]);
  });

  it("tries again with the same id when there is no answer", async () => {
    const ids: string[] = [];
    let calls = 0;
    const run = feed(queue({ id: "q1", text: "bir" }), async (_path, body) => {
      ids.push((body as { client_message_id: string }).client_message_id);
      if (++calls < 3) throw status(0);
    });
    expect(await run.done).toBe(false);
    expect(ids).toEqual(["q1", "q1", "q1"]);
    expect(run.state().items[0].delivery).toBe("delivered");
  });

  it("gives up after its retries and leaves the message queued", async () => {
    let calls = 0;
    const run = feed(queue({ id: "q1", text: "bir" }), async () => { calls++; throw status(0); });
    expect(await run.done).toBe(true);
    expect(calls).toBe(TURN_INPUT_RETRY_DELAYS_MS.length + 1);
    expect(run.state().items[0].delivery).toBeUndefined();
  });

  it("does not try again once the turn ended during the wait before a retry", async () => {
    let running = true;
    let calls = 0;
    let state = queue({ id: "q1", text: "bir" });
    const blocked = await feedTurnInput({
      turnId: "turn-1", target: undefined, stillRunning: () => running,
      post: async () => { calls++; throw status(0); },
      sleep: async () => { running = false; },
      getQueue: () => state, updateQueue: (action) => { state = messageQueueReducer(state, action); },
    });
    expect(blocked).toBe(true);
    expect(calls).toBe(1);
    expect(state.items).toEqual([{ id: "q1", text: "bir" }]);
  });

  it("never hands over a message with attachments or skills, nor anything behind it", async () => {
    const post = vi.fn(async () => undefined);
    const withFile = feed(queue({ id: "q1", text: "dosya", attachments: [{ id: "a", name: "a.png", mime: "image/png", kind: "image", size: 1 }] },
      { id: "q2", text: "iki" }), post);
    expect(await withFile.done).toBe(false);
    const withSkill = feed(queue({ id: "q1", text: "skill", skill_ids: ["s"] }, { id: "q2", text: "iki" }), post);
    expect(await withSkill.done).toBe(false);
    expect(post).not.toHaveBeenCalled();
  });

  it("puts the message back when the turn ends while its request is out", async () => {
    let running = true;
    const run = feed(queue({ id: "q1", text: "bir" }), async () => { running = false; }, () => running);
    expect(await run.done).toBe(false);
    expect(run.state().items).toEqual([{ id: "q1", text: "bir" }]);
  });

  it("knows which handed-over messages the model started on", () => {
    const state = queue({ id: "q1", text: "bir", delivery: "delivered" }, { id: "q2", text: "iki", delivery: "sending" }, { id: "q3", text: "üç" }, { id: "q4", text: "dört" });
    // q3's mark was cleared (a stop, a lost 202) after the model took it: the transcript still decides. q4 never
    // reached the turn and stays.
    expect(processedQueueIds(state, new Set(["q1", "q2", "q3"]))).toEqual(["q1", "q2", "q3"]);
  });
});
