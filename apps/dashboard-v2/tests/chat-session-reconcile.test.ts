import { chatIsDeleted, knownSessionIdsAfterRefresh } from "@/lib/chat-session-reconcile";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

beforeEach(() => { localStorage.clear(); resetSessionSlotsForTests(); });

it("reconciles nothing when the refresh itself failed", () => {
  expect(knownSessionIdsAfterRefresh(null, [{ page: "chat", sessionId: 5 }], new Set())).toBeNull();
});

it("keeps every route to a chat on a server that did not answer", () => {
  const onDown = encodeSessionId("srv1", 4);
  const onUp = encodeSessionId("srv2", 4);
  const routes = [{ page: "chat", sessionId: onDown }, { page: "chat", sessionId: onUp }, { page: "chat", sessionId: 9 },
    { page: "settings" }, { page: "chat", sessionId: null }];
  expect(knownSessionIdsAfterRefresh([9], routes, new Set(["srv1"]))).toEqual([9, onDown]);
  expect(knownSessionIdsAfterRefresh([9], routes, new Set())).toEqual([9]);
});

it("calls a chat deleted only if it is unlisted and its server answered", () => {
  const onDown = encodeSessionId("srv1", 4);
  const onUp = encodeSessionId("srv2", 4);
  expect(chatIsDeleted(onDown, [1], new Set(["srv1"]))).toBe(false);
  expect(chatIsDeleted(onUp, [1], new Set(["srv1"]))).toBe(true);
  expect(chatIsDeleted(onUp, [onUp], new Set())).toBe(false);
  expect(chatIsDeleted(7, [1], new Set(["srv1"]))).toBe(true);
});
