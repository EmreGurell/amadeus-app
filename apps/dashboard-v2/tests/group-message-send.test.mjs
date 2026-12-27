import assert from "node:assert/strict";
import test from "node:test";
import { groupSendAttempt, postGroupMessageAndRefresh } from "../src/components/app/group-message-send.ts";

test("a successful post stays successful when the follow-up refresh fails", async () => {
  let postCount = 0;
  let refreshCount = 0;
  const warnings = [];
  const result = await postGroupMessageAndRefresh(
    async () => { postCount += 1; return { seq: 7 }; },
    async () => { refreshCount += 1; throw new Error("gateway timeout"); },
    (error) => warnings.push(error.message),
  );

  assert.deepEqual(result, { seq: 7 });
  assert.equal(postCount, 1);
  assert.equal(refreshCount, 1);
  assert.deepEqual(warnings, ["gateway timeout"]);
});

test("a failed post rejects and does not start a refresh", async () => {
  let refreshCount = 0;
  await assert.rejects(postGroupMessageAndRefresh(
    async () => { throw new Error("post failed"); },
    async () => { refreshCount += 1; },
    () => {},
  ), /post failed/);
  assert.equal(refreshCount, 0);
});

test("a retry of the same draft keeps its message id; a changed draft gets a new one", () => {
  let counter = 0;
  const newId = () => `id-${++counter}`;
  const first = groupSendAttempt(null, "merhaba", ["coder", "architect"], newId);
  assert.equal(first.id, "id-1");
  assert.equal(groupSendAttempt(first, "merhaba", ["architect", "coder"], newId).id, "id-1");
  assert.equal(groupSendAttempt(first, "merhaba!", ["coder", "architect"], newId).id, "id-2");
  assert.equal(groupSendAttempt(first, "merhaba", ["coder"], newId).id, "id-3");
  assert.equal(groupSendAttempt(first, "merhaba", undefined, newId).id, "id-4");
});
