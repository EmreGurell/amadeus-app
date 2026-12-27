import assert from "node:assert/strict";
import test from "node:test";
import { permissionLabel } from "@amadeus/chat-core";

test("shared chat core resolves through its package export", () => {
  assert.equal(permissionLabel("fsroot:r:/project"), "/project · okuma");
});
