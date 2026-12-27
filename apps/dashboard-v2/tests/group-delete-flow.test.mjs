import assert from "node:assert/strict";
import test from "node:test";
import { runGroupDeleteFlow } from "../src/components/app/group-delete-flow.ts";

test("open groups close before delete and refresh the room list", async () => {
  const calls = [];

  await runGroupDeleteFlow({
    isOpen: true,
    closeRoom: async () => { calls.push("close"); },
    deleteRoom: async () => { calls.push("delete"); },
    refreshRooms: async () => { calls.push("refresh"); },
  });

  assert.deepEqual(calls, ["close", "delete", "refresh"]);
});

test("closed groups keep the delete-only flow", async () => {
  const calls = [];

  await runGroupDeleteFlow({
    isOpen: false,
    closeRoom: async () => { calls.push("close"); },
    deleteRoom: async () => { calls.push("delete"); },
    refreshRooms: async () => { calls.push("refresh"); },
  });

  assert.deepEqual(calls, ["delete", "refresh"]);
});

test("a failed delete after closing refreshes the list and preserves the error", async () => {
  const calls = [];
  const deleteError = new Error("delete failed");

  await assert.rejects(runGroupDeleteFlow({
    isOpen: true,
    closeRoom: async () => { calls.push("close"); },
    deleteRoom: async () => { calls.push("delete"); throw deleteError; },
    refreshRooms: async () => { calls.push("refresh"); },
  }), (error) => error === deleteError);

  assert.deepEqual(calls, ["close", "delete", "refresh"]);
});

test("a failed delete refreshes the list for an already closed group", async () => {
  const calls = [];

  await assert.rejects(runGroupDeleteFlow({
    isOpen: false,
    closeRoom: async () => { calls.push("close"); },
    deleteRoom: async () => { calls.push("delete"); throw new Error("delete failed"); },
    refreshRooms: async () => { calls.push("refresh"); },
  }), /delete failed/);

  assert.deepEqual(calls, ["delete", "refresh"]);
});

test("a running participant conflict names the agent and tells the user to wait", async () => {
  const calls = [];
  const error = { body: JSON.stringify({ error: "Çalışan ajan var: Coder" }) };

  await assert.rejects(runGroupDeleteFlow({
    isOpen: true,
    closeRoom: async () => { calls.push("close"); },
    deleteRoom: async () => { calls.push("delete"); throw error; },
    refreshRooms: async () => { calls.push("refresh"); },
  }), (result) => result.message === "Coder hâlâ çalışıyor; bitmesini bekle");

  assert.deepEqual(calls, ["close", "delete", "refresh"]);
});
