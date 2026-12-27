import assert from "node:assert/strict";
import test from "node:test";
import {
  attachmentReducer,
  canSubmitAttachments,
  classifyAttachmentName,
  createUploadingAttachment,
  forkAttachmentsForComposer,
  formatAttachmentSize,
  MAX_ATTACHMENT_BYTES,
  MAX_CHAT_ATTACHMENTS,
  preflightAttachmentFiles,
  queuedMessage,
  retryMessagePayload,
  transcriptAttachmentIds,
  unreferencedAttachmentIds,
  unsupportedAttachmentMessage,
} from "../src/lib/attachment-state.mjs";
import { messageQueueReducer } from "../src/lib/message-queue-state.mjs";

const image = { id: "local-1", fileName: "screen.png", kind: "image", size: 3_000, status: "ready",
  metadata: { id: "gateway-1", name: "screen.png", kind: "image", mime: "image/png", size: 3_000 } };

test("attachment preflight accepts supported image, PDF, text, and code extensions", () => {
  for (const [name, kind] of [["screen.webp", "image"], ["terms.pdf", "pdf"], ["notes.md", "text"], ["Dockerfile", "text"]]) {
    assert.equal(classifyAttachmentName(name), kind);
  }
  assert.equal(classifyAttachmentName("report.docx"), null);
});

test("preflight rejects oversized and over-count files without adding them", () => {
  const oversized = preflightAttachmentFiles([{ name: "large.pdf", size: MAX_ATTACHMENT_BYTES + 1 }], 0);
  const overCount = preflightAttachmentFiles([{ name: "last.txt", size: 10 }], MAX_CHAT_ATTACHMENTS);
  assert.equal(oversized.accepted.length, 0);
  assert.match(oversized.rejected[0].reason, /20 MB/);
  assert.equal(overCount.accepted.length, 0);
  assert.match(overCount.rejected[0].reason, /10 dosya/);
});

test("attachment reducer moves uploads through loading, ready, error, and removed states", () => {
  let items = attachmentReducer([], { type: "add", item: createUploadingAttachment("local-1", "screen.png", "image", 3000) });
  assert.equal(items[0].status, "uploading");
  items = attachmentReducer(items, { type: "ready", id: "local-1", metadata: image.metadata });
  assert.equal(items[0].status, "ready");
  items = attachmentReducer(items, { type: "error", id: "local-1", message: "failed" });
  assert.equal(items[0].status, "ready");
  items = attachmentReducer(items, { type: "remove", id: "local-1" });
  assert.deepEqual(items, []);
  items = attachmentReducer(items, { type: "add", item: createUploadingAttachment("local-2", "lost.png", "image", 20) });
  items = attachmentReducer(items, { type: "error", id: "local-2", message: "failed" });
  assert.equal(items[0].status, "error");
  assert.equal(canSubmitAttachments(items, { image: true, pdf: true, text: true }), false);
});

test("only ready attachments with selected-target support can be submitted", () => {
  assert.equal(canSubmitAttachments([image], null), false);
  assert.equal(canSubmitAttachments([image], { image: false, pdf: true, text: true }), false);
  assert.equal(canSubmitAttachments([image], { image: true, pdf: true, text: true }), true);
  assert.equal(canSubmitAttachments([], null), true);
});

test("unsupported image capability produces a named-model warning and blocks submit", () => {
  assert.equal(unsupportedAttachmentMessage("image", "llama3.1:8b"),
    "Bu model görselleri okuyamıyor (llama3.1:8b). Görsel destekleyen bir model seç ya da görseli kaldır.");
  assert.equal(unsupportedAttachmentMessage("image", "qwen", "vision argümanı uyumsuz"),
    "Bu model görselleri okuyamıyor (qwen). Görsel destekleyen bir model seç ya da görseli kaldır. vision argümanı uyumsuz");
});

test("queued messages carry a snapshot of ready attachment metadata and can be restored", () => {
  const queued = { id: "queue-1", ...queuedMessage("Compare these", [image]) };
  const queue = messageQueueReducer({ items: [], paused: false }, { type: "enqueue", message: queued });
  const restored = attachmentReducer([], { type: "restore", items: queued.attachments.map((metadata, index) => ({
    id: `restored-${index}`, fileName: metadata.name, kind: metadata.kind, size: metadata.size, status: "ready", metadata,
  })) });
  assert.equal(queued.attachments[0].id, "gateway-1");
  assert.equal(queue.items[0].attachments[0].name, "screen.png");
  assert.equal(messageQueueReducer(queue, { type: "remove", id: "queue-1" }).items.length, 0);
  assert.equal(restored[0].metadata.name, "screen.png");
  assert.equal(formatAttachmentSize(2_516_582), "2,4 MB");
});

test("stopping during preflight restores a queued message with its attachments", () => {
  const message = { id: "queue-stopped", ...queuedMessage("Compare these", [image]) };
  const queued = messageQueueReducer({ items: [], paused: false }, { type: "enqueue", message });
  const removedForSend = messageQueueReducer(queued, { type: "remove", id: message.id });
  const restored = messageQueueReducer(removedForSend, { type: "restore", message });
  const paused = messageQueueReducer(restored, { type: "pause" });

  assert.deepEqual(paused, { items: [message], paused: true });
});

test("fork attachments return to the composer as ready removable files", () => {
  const restored = forkAttachmentsForComposer([image.metadata], () => "fork-item");
  assert.deepEqual(restored, [{ ...image, id: "fork-item" }]);
  assert.equal(canSubmitAttachments(restored, { image: true, pdf: true, text: true }), true);
  assert.deepEqual(queuedMessage("edited fork prompt", restored), {
    text: "edited fork prompt",
    attachments: [image.metadata],
  });
});

test("retry payload keeps the original message attachments", () => {
  assert.deepEqual(retryMessagePayload({ text: "  try again  ", attachments: [image.metadata] }), {
    prompt: "try again",
    attachments: [image.metadata],
  });
  assert.deepEqual(retryMessagePayload({ text: "try again" }), { prompt: "try again", attachments: [] });
});

test("composer and queue cleanup preserve attachments referenced by persisted or pending transcript items", () => {
  const pending = { ...image.metadata, id: "pending-message-attachment" };
  const orphan = { ...image.metadata, id: "orphan-attachment" };
  const references = transcriptAttachmentIds([
    { kind: "user", attachments: [image.metadata] },
    { kind: "user", status: "pending", attachments: [pending] },
  ]);

  assert.deepEqual(unreferencedAttachmentIds([image.metadata, pending, orphan], references), [orphan.id]);
});
