import { apiTargetOf, bodylessTargetTail, decodeSessionId, encodeSessionId, resetSessionSlotsForTests, resolveSessionPath,
  shellSession, slotForServer, targetOfSessionId, targetTail } from "@/lib/session-ref";
import type { ChatSession } from "@/lib/api";

beforeEach(() => { localStorage.clear(); resetSessionSlotsForTests(); });

const row: ChatSession = {
  id: 12, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: 3, adhoc_workdir: null, cli_session_id: "cli", title: "t", created_at: "2026-10-25T00:00:00Z",
  parent_session_id: 9, chat_project_id: 4,
};

it("keeps this Mac's ids as they are and gives each server its own id range", () => {
  expect(encodeSessionId("local", 12)).toBe(12);
  const first = encodeSessionId("aaa", 12);
  const second = encodeSessionId("bbb", 12);
  expect(first).not.toBe(second);
  expect(first).not.toBe(12);
  expect(decodeSessionId(first)).toEqual({ target: "aaa", id: 12 });
  expect(decodeSessionId(second)).toEqual({ target: "bbb", id: 12 });
  expect(decodeSessionId(12)).toEqual({ target: "local", id: 12 });
  expect(Number.isSafeInteger(encodeSessionId("bbb", 2 ** 32 - 1))).toBe(true);
});

it("remembers slots across reloads and never hands a slot out twice", () => {
  const first = slotForServer("aaa");
  const second = slotForServer("bbb");
  expect(new Set([first, second]).size).toBe(2);
  resetSessionSlotsForTests();
  expect(slotForServer("aaa")).toBe(first);
  expect(slotForServer("bbb")).toBe(second);
  expect(slotForServer("ccc")).toBeGreaterThan(second);
});

it("survives unusable storage", () => {
  localStorage.setItem("amadeus.v2.serverSlots", "{not json");
  resetSessionSlotsForTests();
  expect(slotForServer("aaa")).toBeGreaterThan(0);
  localStorage.setItem("amadeus.v2.serverSlots", JSON.stringify({ aaa: -3, bbb: "x", ccc: 2 ** 40 }));
  resetSessionSlotsForTests();
  expect(slotForServer("bbb")).toBe(1);
});

it("names an id whose server is gone with a target Rust will refuse", () => {
  const id = 7 * 2 ** 32 + 5;
  expect(decodeSessionId(id)).toEqual({ target: "slot7", id: 5 });
  expect(targetOfSessionId(id)).toBe("slot7");
});

it("sends a /chat/sessions/<shell id> path to its server with the server's own id", () => {
  const shell = encodeSessionId("aaa", 12);
  expect(resolveSessionPath(`/chat/sessions/${shell}/messages`)).toEqual({ target: "aaa", path: "/chat/sessions/12/messages" });
  expect(resolveSessionPath(`/chat/sessions/${shell}`)).toEqual({ target: "aaa", path: "/chat/sessions/12" });
  expect(resolveSessionPath(`/chat/sessions/${shell}?x=1`)).toEqual({ target: "aaa", path: "/chat/sessions/12?x=1" });
  expect(resolveSessionPath("/chat/sessions/12/messages")).toEqual({ target: undefined, path: "/chat/sessions/12/messages" });
  expect(resolveSessionPath("/chat/sessions/search?q=a")).toEqual({ target: undefined, path: "/chat/sessions/search?q=a" });
  expect(resolveSessionPath("/projects")).toEqual({ target: undefined, path: "/projects" });
});

it("moves a server's chat into this app's id space and out of this Mac's projects", () => {
  expect(shellSession("local", row)).toBe(row);
  const shell = shellSession("aaa", row);
  expect(shell.id).toBe(encodeSessionId("aaa", 12));
  expect(shell.parent_session_id).toBe(encodeSessionId("aaa", 9));
  expect(shell.project_id).toBeNull();
  expect(shell.chat_project_id).toBeNull();
  expect(shell.title).toBe("t");
  expect(shellSession("aaa", { ...row, parent_session_id: null }).parent_session_id).toBeNull();
});

it("adds target arguments to a call only for a server", () => {
  expect(apiTargetOf("local")).toBeUndefined();
  expect(apiTargetOf(undefined)).toBeUndefined();
  expect(apiTargetOf("aaa")).toBe("aaa");
  expect(targetTail("local")).toEqual([]);
  expect(targetTail("aaa")).toEqual([undefined, undefined, "aaa"]);
  expect(bodylessTargetTail("local")).toEqual([]);
  expect(bodylessTargetTail("aaa")).toEqual([undefined, undefined, undefined, "aaa"]);
});
