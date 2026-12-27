import assert from "node:assert/strict";
import test from "node:test";
import { messageQueueReducer, midTurnCandidate, queueHeadDelivered } from "../src/lib/message-queue-state.mjs";

// N41: queued messages handed to the running turn.

const state = (...items) => ({ items, paused: false });

test("a handed-over message is marked, then becomes an ordinary queued message again", () => {
  let queue = state({ id: "a", text: "bir" }, { id: "b", text: "iki" });
  queue = messageQueueReducer(queue, { type: "deliver", id: "a", delivery: "sending" });
  queue = messageQueueReducer(queue, { type: "deliver", id: "a", delivery: "delivered" });
  assert.equal(queue.items[0].delivery, "delivered");
  assert.equal(queueHeadDelivered(queue), true);
  const same = messageQueueReducer(queue, { type: "deliver", id: "missing", delivery: "delivered" });
  assert.equal(same, queue);
  queue = messageQueueReducer(queue, { type: "undeliver" });
  assert.deepEqual(queue.items, [{ id: "a", text: "bir" }, { id: "b", text: "iki" }]);
  assert.equal(queueHeadDelivered(queue), false);
  assert.equal(messageQueueReducer(queue, { type: "undeliver" }), queue);
});

test("undeliver can name the messages it puts back", () => {
  let queue = state({ id: "a", text: "bir", delivery: "delivered" }, { id: "b", text: "iki", delivery: "delivered" });
  queue = messageQueueReducer(queue, { type: "undeliver", ids: ["b"] });
  assert.deepEqual(queue.items.map((item) => item.delivery), ["delivered", undefined]);
});

test("a restored message is never still marked as handed over", () => {
  const queue = messageQueueReducer(state(), { type: "restore", message: { id: "a", text: "bir", delivery: "delivered" } });
  assert.deepEqual(queue.items, [{ id: "a", text: "bir" }]);
});

test("the candidate keeps the queue's order", () => {
  assert.equal(midTurnCandidate(state({ id: "a", text: "bir" }, { id: "b", text: "iki" })).id, "a");
  assert.equal(midTurnCandidate(state({ id: "a", text: "bir", delivery: "delivered" }, { id: "b", text: "iki" })).id, "b");
  // One request at a time.
  assert.equal(midTurnCandidate(state({ id: "a", text: "bir", delivery: "sending" }, { id: "b", text: "iki" })), null);
  // A message that waits for a turn of its own holds back everything behind it.
  assert.equal(midTurnCandidate(state({ id: "a", text: "dosya", attachments: [{ id: "x" }] }, { id: "b", text: "iki" })), null);
  assert.equal(midTurnCandidate(state({ id: "a", text: "skill", skill_ids: ["s"] }, { id: "b", text: "iki" })), null);
  assert.equal(midTurnCandidate({ items: [{ id: "a", text: "bir" }], paused: true }), null);
  assert.equal(midTurnCandidate(state({ id: "a", text: "bir", delivery: "delivered" })), null);
});
