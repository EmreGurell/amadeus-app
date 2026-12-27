import assert from "node:assert/strict";
import test from "node:test";
import {
  deleteUnboundOrQueueAttachments,
  queueAbandonedDraftAttachments,
  queueUnpersistedMessageAttachments,
} from "../src/lib/chat-attachment-cleanup.ts";
import { messageQueueReducer } from "../src/lib/message-queue-state.mjs";

const metadata = (id) => ({ id, name: "note.txt", kind: "text", mime: "text/plain", size: 4 });
const item = (id) => ({ id, fileName: "note.txt", kind: "text", size: 4, status: "ready", metadata: metadata(id) });

test("abandoning a failed fork draft queues potentially bound attachments and keeps retained references", async () => {
  const calls = [];
  const retained = "retained-attachment";
  const parentAttachment = "parent-attachment";
  const errors = [];
  const queued = await queueAbandonedDraftAttachments(
    [item(retained), item(parentAttachment)],
    new Set([retained]),
    {
      queueRelease: async (ids) => { calls.push(["queue", ids]); },
      onError: (id, error) => errors.push([id, String(error)]),
    },
  );

  assert.deepEqual(queued, [parentAttachment]);
  assert.deepEqual(calls, [["queue", [parentAttachment]]]);
  assert.deepEqual(errors, []);
});

test("abandoning a first-turn draft queues its submitted attachment", async () => {
  const calls = [];
  const errors = [];
  const id = "first-turn-attachment";
  const queued = await queueAbandonedDraftAttachments([item(id)], new Set(), {
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: (attachmentId, error) => errors.push([attachmentId, String(error)]),
  });

  assert.deepEqual(queued, [id]);
  assert.deepEqual(calls, [["queue", [id]]]);
  assert.deepEqual(errors, []);
});

test("failed transcript persistence queues attachments from the optimistic message", async () => {
  const calls = [];
  const errors = [];
  const id = "optimistic-message-attachment";
  const queued = await queueUnpersistedMessageAttachments([id, id], {
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: (attachmentId, error) => errors.push([attachmentId, String(error)]),
  });

  assert.deepEqual(queued, [id]);
  assert.deepEqual(calls, [["queue", [id]]]);
  assert.deepEqual(errors, []);
});

test("failed transcript persistence does not queue attachments restored to the composer", async () => {
  const calls = [];
  let restores = 0;
  const queued = await queueUnpersistedMessageAttachments(["restored-attachment"], {
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: () => assert.fail("restored attachment should not be queued"),
  }, () => { restores += 1; return true; });

  assert.deepEqual(queued, []);
  assert.equal(restores, 1);
  assert.deepEqual(calls, []);
});

test("failed transcript persistence does not queue attachments on a requeued message", async () => {
  const calls = [];
  const message = { id: "queued-message", attachments: [{ id: "queued-attachment" }] };
  const initial = messageQueueReducer({ items: [], paused: false }, { type: "enqueue", message });
  const inFlight = messageQueueReducer(initial, { type: "remove", id: message.id });
  const requeued = messageQueueReducer(inFlight, { type: "restore", message });
  const queued = await queueUnpersistedMessageAttachments(["queued-attachment"], {
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: () => assert.fail("requeued attachment should not be queued for release"),
  }, () => requeued.items.some((item) => item.attachments.some(({ id }) => id === "queued-attachment")));

  assert.deepEqual(queued, []);
  assert.deepEqual(requeued.items, [message]);
  assert.deepEqual(calls, []);
});

test("failed transcript persistence queues attachments that could not return to the composer", async () => {
  const calls = [];
  const queued = await queueUnpersistedMessageAttachments(["abandoned-attachment"], {
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: (id, error) => assert.fail(`${id}: ${error}`),
  }, () => false);

  assert.deepEqual(queued, ["abandoned-attachment"]);
  assert.deepEqual(calls, [["queue", ["abandoned-attachment"]]]);
});

test("DELETE 409 queues the attachment for backend release", async () => {
  const calls = [];
  const errors = [];
  const id = "already-bound-attachment";
  const cleaned = await deleteUnboundOrQueueAttachments([id], new Set(), {
    deleteUnbound: async (attachmentId) => {
      calls.push(["delete", attachmentId]);
      throw Object.assign(new Error("HTTP 409: attachment is bound"), { status: 409 });
    },
    queueRelease: async (ids) => { calls.push(["queue", ids]); },
    onError: (attachmentId, error) => errors.push([attachmentId, String(error)]),
  });

  assert.deepEqual(cleaned, [id]);
  assert.deepEqual(calls, [["delete", id], ["queue", [id]]]);
  assert.deepEqual(errors, []);
});
