import { apiJson, apiJsonCancellable, apiStream } from "@/lib/api";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class { onmessage: unknown } }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn() }));

beforeEach(() => {
  localStorage.clear(); resetSessionSlotsForTests();
  mocks.invoke.mockReset().mockResolvedValue({ status: 200, body: "{}" });
});

it("sends nothing extra for this Mac", async () => {
  await apiJson("backend", "GET", "/chat/sessions");
  expect(mocks.invoke).toHaveBeenCalledWith("api_request", { service: "backend", method: "GET", path: "/chat/sessions", body: undefined });
  await apiJson("backend", "GET", "/chat/sessions/12/messages", undefined, undefined, undefined, "local");
  expect(mocks.invoke.mock.calls[1][1]).toEqual({ service: "backend", method: "GET", path: "/chat/sessions/12/messages", body: undefined });
});

it("sends an explicit target with the call", async () => {
  await apiJson("gateway", "POST", "/v1/harness/approvals/ap-1", { decision: "once" }, undefined, undefined, "srv1");
  expect(mocks.invoke).toHaveBeenCalledWith("api_request", expect.objectContaining({ service: "gateway", path: "/v1/harness/approvals/ap-1", target: "srv1" }));
  const cancellable = apiJsonCancellable("backend", "GET", "/accounts", undefined, 5000, "srv1");
  await cancellable.promise;
  expect(mocks.invoke.mock.calls[1][1]).toMatchObject({ target: "srv1", timeoutMs: 5000 });
});

it("routes /chat/sessions/<shell id> to the server it belongs to, with the server's own id", async () => {
  const shell = encodeSessionId("srv1", 12);
  await apiJson("backend", "PATCH", `/chat/sessions/${shell}/messages`, { items: [] });
  expect(mocks.invoke).toHaveBeenCalledWith("api_request", expect.objectContaining({ path: "/chat/sessions/12/messages", target: "srv1" }));
  await apiJson("backend", "DELETE", `/chat/sessions/${shell}`);
  expect(mocks.invoke.mock.calls[1][1]).toMatchObject({ path: "/chat/sessions/12", target: "srv1" });
});

it("lets an id whose server is gone reach Rust under a name it refuses", async () => {
  await apiJson("backend", "GET", `/chat/sessions/${7 * 2 ** 32 + 5}/messages`);
  expect(mocks.invoke.mock.calls[0][1]).toMatchObject({ path: "/chat/sessions/5/messages", target: "slot7" });
});

it("streams to the target", () => {
  apiStream("gateway", "POST", "/v1/chat/stream", {}, () => {}, undefined, "srv1");
  expect(mocks.invoke).toHaveBeenCalledWith("api_stream", expect.objectContaining({ target: "srv1", path: "/v1/chat/stream" }));
  apiStream("gateway", "POST", "/v1/chat/stream", {}, () => {});
  expect(mocks.invoke.mock.calls[1][1]).not.toHaveProperty("target");
});
