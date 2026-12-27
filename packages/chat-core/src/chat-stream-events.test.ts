import assert from "node:assert/strict";
import test from "node:test";
import { isStreamEventAllowed } from "./chat-stream-events.ts";

test("known stream event types are allowed", () => {
  for (const type of [
    "text", "thinking", "tool_use", "tool_result", "error", "done",
    "approval_request", "waiting_account", "session", "image_generation", "approval.decided", "compact", "compacting",
  ]) {
    assert.equal(isStreamEventAllowed(type), true, type);
  }
});

test("unknown stream event types are rejected", () => {
  for (const type of ["", "unknown", "Text", "fast_mode_warning"]) {
    assert.equal(isStreamEventAllowed(type), false, type);
  }
});

test("user_message is allowed (N41)", () => {
  assert.equal(isStreamEventAllowed("user_message"), true);
});

test("provider_retry is allowed (H3.1f-2)", () => {
  assert.equal(isStreamEventAllowed("provider_retry"), true);
});

test("account_switch is allowed (H3.2c)", () => {
  assert.equal(isStreamEventAllowed("account_switch"), true);
});

test("notice is allowed (H3.6h)", () => {
  assert.equal(isStreamEventAllowed("notice"), true);
});

test("plan_mode is allowed (H5.1f)", () => {
  assert.equal(isStreamEventAllowed("plan_mode"), true);
});

test("goal is allowed (H7.1c)", () => {
  assert.equal(isStreamEventAllowed("goal"), true);
});

test("user_file is allowed (H7.3c-1)", () => {
  assert.equal(isStreamEventAllowed("user_file"), true);
});

test("user_artifact is allowed (H7.3d-1)", () => {
  assert.equal(isStreamEventAllowed("user_artifact"), true);
});

test("user_notice is allowed (H7.3a)", () => {
  assert.equal(isStreamEventAllowed("user_notice"), true);
});
