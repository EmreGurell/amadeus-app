import assert from "node:assert/strict";
import test from "node:test";
import {
  attachmentContentDisposition,
  normalizeAttachmentUploadError,
  shouldRetryAttachmentUpload,
} from "../src/lib/attachment-upload.mjs";

test("attachment filenames use RFC 5987 encoding for Unicode and header control characters", () => {
  assert.equal(attachmentContentDisposition("résumé\r\n\"(final)*.txt"),
    "attachment; filename*=UTF-8''r%C3%A9sum%C3%A9%0D%0A%22%28final%29%2A.txt");
});

test("only a structured connection failure can retry an attachment upload", () => {
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError({
    kind: "connect", message: "Gateway bağlantısı kurulamadı.",
  })), true);
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError({ kind: "timeout", message: "timeout" })), false);
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError({ kind: "http", status: 503, message: "busy" })), false);
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError({ kind: "local", message: "bad header", status: 0 })), false);
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError("invoke failed")), false);
  assert.equal(shouldRetryAttachmentUpload(normalizeAttachmentUploadError(new Error(
    JSON.stringify({ kind: "connect", message: "Gateway bağlantısı kurulamadı." }),
  ))), true);
});

test("interrupted uploads tell the user to remove and re-add the attachment", () => {
  for (const error of [
    normalizeAttachmentUploadError({ kind: "timeout", message: "request timed out" }),
    normalizeAttachmentUploadError({ kind: "http", message: "response stream ended" }),
  ]) {
    assert.equal(error.message, "Yükleme yarıda kesildi, yeniden ekle");
  }
  assert.equal(normalizeAttachmentUploadError({ kind: "http", status: 413, message: "Dosya çok büyük" }).message,
    "Dosya çok büyük");
});
