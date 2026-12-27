import assert from "node:assert/strict";
import test from "node:test";
import { groupNoticeForRoute } from "../src/components/app/group-notice.ts";

test("a group startup notice follows its group route and clears on another route", () => {
  const notice = { groupId: "group-1", message: "Turu başlatılamadı" };

  assert.deepEqual(groupNoticeForRoute(notice, { page: "group-chat", groupId: "group-1" }), notice);
  assert.equal(groupNoticeForRoute(notice, { page: "group-chat", groupId: "group-2" }), null);
  assert.equal(groupNoticeForRoute(notice, { page: "chat" }), null);
});
