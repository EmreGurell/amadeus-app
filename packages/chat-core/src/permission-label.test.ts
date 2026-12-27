import assert from "node:assert/strict";
import test from "node:test";
import { filesystemPermission, permissionLabel } from "./permission-label.ts";

test("read-only filesystem permission includes its root and access label", () => {
  assert.deepEqual(filesystemPermission("fsroot:r:/project"), {
    root: "/project", access: "okuma",
  });
  assert.equal(permissionLabel("fsroot:r:/project"), "/project · okuma");
});

test("read-write filesystem permission includes its root and access label", () => {
  assert.deepEqual(filesystemPermission("fsroot:rw:/project"), {
    root: "/project", access: "okuma ve yazma",
  });
  assert.equal(permissionLabel("fsroot:rw:/project"), "/project · okuma ve yazma");
});

test("plain signatures are preserved", () => {
  assert.equal(filesystemPermission("shell:git status"), null);
  assert.equal(permissionLabel("shell:git status"), "shell:git status");
});
