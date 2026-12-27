const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ Channel: class {}, invoke: mocks.invoke }));
import { apiStream } from "@/lib/api";

beforeEach(() => { mocks.invoke.mockReset(); });

it("delivers the turn header before lines and waits for end, not the header, to finish", async () => {
  let complete!: () => void;
  mocks.invoke.mockImplementation(() => new Promise<void>((resolve) => { complete = resolve; }));
  const headers = vi.fn();
  const lines = vi.fn();
  const stream = apiStream("gateway", "POST", "/v1/chat/stream", {}, lines, headers);
  const channel = mocks.invoke.mock.calls[0][1].onLine;
  let ended = false;
  void stream.done.then(() => { ended = true; });
  channel.onmessage({ kind: "headers", turn_id: "turn-header" });
  expect(headers).toHaveBeenCalledExactlyOnceWith("turn-header");
  expect(lines).not.toHaveBeenCalled();
  complete();
  await Promise.resolve();
  await Promise.resolve();
  expect(ended).toBe(false);
  channel.onmessage({ kind: "line", line: '{"type":"done","seq":1}' });
  channel.onmessage({ kind: "end" });
  await stream.done;
  expect(lines).toHaveBeenCalledExactlyOnceWith('{"type":"done","seq":1}');
});

it("forwards a reattach GET and keeps proxy detach separate from gateway cancellation", async () => {
  mocks.invoke.mockImplementation(async () => undefined);
  const stream = apiStream("gateway", "GET", "/v1/chat/turns/turn-header/events?after=4", null, vi.fn());
  const args = mocks.invoke.mock.calls[0][1];
  expect(args).toMatchObject({ service: "gateway", method: "GET",
    path: "/v1/chat/turns/turn-header/events?after=4", body: null });
  await stream.cancel();
  expect(mocks.invoke).toHaveBeenLastCalledWith("api_stream_cancel", { streamId: args.streamId });
  args.onLine.onmessage({ kind: "end" });
  await stream.done;
  expect(mocks.invoke).toHaveBeenCalledTimes(2);
});
