import { resolveChatEnvironment, type ChatEnvironmentInput } from "@/lib/chat-environment";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

beforeEach(() => { localStorage.clear(); resetSessionSlotsForTests(); });
const servers = [
  { id: "a1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true },
  { id: "b2", name: "Ev", url: "https://home.example.test", signed_in: false },
];
const draft = (patch: Partial<ChatEnvironmentInput> = {}): ChatEnvironmentInput => ({
  sessionId: null, forkParentId: null, forceLocal: false, draftChoice: undefined, defaultEnv: "local", servers, ...patch,
});

it("starts a new chat in the default environment", () => {
  expect(resolveChatEnvironment(draft())).toBe("local");
  expect(resolveChatEnvironment(draft({ defaultEnv: "a1" }))).toBe("a1");
});

it("lets the draft's chip override the default", () => {
  expect(resolveChatEnvironment(draft({ defaultEnv: "a1", draftChoice: "local" }))).toBe("local");
  expect(resolveChatEnvironment(draft({ draftChoice: "a1" }))).toBe("a1");
});

it("never starts a chat on a server that is not signed in or not saved", () => {
  expect(resolveChatEnvironment(draft({ defaultEnv: "b2" }))).toBe("local");
  expect(resolveChatEnvironment(draft({ draftChoice: "b2", defaultEnv: "a1" }))).toBe("a1");
  expect(resolveChatEnvironment(draft({ draftChoice: "gone" }))).toBe("local");
  expect(resolveChatEnvironment(draft({ defaultEnv: "a1", servers: undefined }))).toBe("local");
});

it("keeps an existing chat where it was started, whatever the settings say", () => {
  expect(resolveChatEnvironment(draft({ sessionId: 12, defaultEnv: "a1" }))).toBe("local");
  const shell = encodeSessionId("a1", 12);
  expect(resolveChatEnvironment(draft({ sessionId: shell, defaultEnv: "local", draftChoice: "local" }))).toBe("a1");
  // Even when its server is no longer listed or signed in: the chat does not move.
  expect(resolveChatEnvironment(draft({ sessionId: shell, servers: [] }))).toBe("a1");
});

it("starts a fork where its parent lives", () => {
  expect(resolveChatEnvironment(draft({ forkParentId: encodeSessionId("a1", 4), defaultEnv: "local" }))).toBe("a1");
  expect(resolveChatEnvironment(draft({ forkParentId: 4, defaultEnv: "a1" }))).toBe("local");
});

it("keeps chat projects and Quick Chat on this Mac", () => {
  expect(resolveChatEnvironment(draft({ forceLocal: true, defaultEnv: "a1", draftChoice: "a1" }))).toBe("local");
  expect(resolveChatEnvironment(draft({ forceLocal: true, sessionId: encodeSessionId("a1", 4) }))).toBe("a1");
});

it("keeps a draft whose first turn is running where that turn started, whatever the settings say now", () => {
  expect(resolveChatEnvironment(draft({ startedEnv: "a1", defaultEnv: "local", draftChoice: undefined }))).toBe("a1");
  expect(resolveChatEnvironment(draft({ startedEnv: "a1", defaultEnv: "local", draftChoice: "local" }))).toBe("a1");
  expect(resolveChatEnvironment(draft({ startedEnv: null, defaultEnv: "a1" }))).toBe("a1");
  // Once the chat exists, its own id says where it is.
  expect(resolveChatEnvironment(draft({ sessionId: 12, startedEnv: "a1" }))).toBe("local");
});
