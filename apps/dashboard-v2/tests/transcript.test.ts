import { emptyTranscript, fromWire, toWire, transcriptReducer, type TranscriptState } from "../src/lib/transcript";
import { isStreamEventAllowed } from "../src/lib/chat-stream-events";

const attachment = {
  id: "0123456789abcdefghijklmnopqrstuv",
  name: "generated.png",
  kind: "image" as const,
  mime: "image/png",
  size: 8192,
  width: 1024,
  height: 1024,
};

function event(state: TranscriptState, id: string, value: Record<string, unknown>): TranscriptState {
  return transcriptReducer(state, { type: "event", id, event: value });
}

it("preserves stable message ids through repeated wire round trips", () => {
  const live = transcriptReducer(emptyTranscript, { type: "user", id: "client-user-id", text: "hello" }).items;
  const wire = toWire(live);
  expect(wire[0].id).toBe("client-user-id");
  expect(fromWire(wire)[0].id).toBe("client-user-id");
  expect(toWire(fromWire(wire))).toEqual(wire);
});

describe("image generation transcript events", () => {
  it("allows image generation through the chat stream filter", () => {
    expect(isStreamEventAllowed("image_generation")).toBe(true);
    expect(isStreamEventAllowed("unknown_event")).toBe(false);
  });

  it("updates one in-progress item when the matching generation completes", () => {
    let state = event(emptyTranscript, "thinking-1", { type: "thinking", delta: "hazırlanıyor" });
    state = event(state, "start-1", { type: "image_generation", call_id: "call-1", status: "in_progress" });
    state = event(state, "text-2", { type: "text", delta: "hazır" });
    state = event(state, "finish-1", {
      type: "image_generation", call_id: "call-1", status: "completed", attachment,
    });

    expect(state.items).toHaveLength(3);
    expect(state.items[1]).toMatchObject({
      id: "start-1", kind: "image", callId: "call-1", completed: true, isError: false,
      attachments: [attachment],
    });
    expect(state.items[2]).toMatchObject({ id: "text-2", kind: "text", text: "hazır" });
    expect(state.openThinkingId).toBeNull();
    expect(state.openTextId).toBeNull();
  });

  it("shows a completed event even when no in-progress event arrived", () => {
    const state = event(emptyTranscript, "finish-1", {
      type: "image_generation", call_id: "call-1", status: "completed", attachment,
    });

    expect(state.items).toEqual([{
      id: "finish-1", kind: "image", callId: "call-1", completed: true, isError: false,
      attachments: [attachment], text: undefined,
    }]);
  });

  it("stores failed generations as a completed error item", () => {
    const state = event(emptyTranscript, "failed-1", {
      type: "image_generation", call_id: "call-1", status: "failed", message: "Görsel üretilemedi.",
    });

    expect(state.items[0]).toMatchObject({
      id: "failed-1", kind: "image", callId: "call-1", completed: true, isError: true,
      text: "Görsel üretilemedi.",
    });
    expect(state.items[0]?.attachments).toBeUndefined();
  });

  it("fails in-progress images when the turn ends with an error", () => {
    let state = event(emptyTranscript, "start-1", {
      type: "image_generation", call_id: "call-1", status: "in_progress",
    });
    state = event(state, "tool-1", { type: "tool_use", call_id: "tool-1", tool: "render", input: {} });
    const pendingTool = state.items[1];

    state = event(state, "error-1", { type: "error", message: "Akış hatası" });

    expect(state.items[0]).toMatchObject({
      kind: "image", completed: true, isError: true, text: "Görsel oluşturulamadı.",
    });
    expect(toWire(state.items)[0]).toMatchObject({
      kind: "image", is_error: true, text: "Görsel oluşturulamadı.",
    });
    expect(state.items[1]).toBe(pendingTool);
  });

  it("fails in-progress images when the turn ends normally", () => {
    let state = event(emptyTranscript, "start-1", {
      type: "image_generation", call_id: "call-1", status: "in_progress",
    });

    state = event(state, "done-1", { type: "done" });

    expect(state.items[0]).toMatchObject({
      kind: "image", completed: true, isError: true, text: "Görsel oluşturulamadı.",
    });
  });

  it("does not change a completed image when the turn ends", () => {
    let state = event(emptyTranscript, "finish-1", {
      type: "image_generation", call_id: "call-1", status: "completed", attachment,
    });
    const completedImage = state.items[0];

    state = event(state, "done-1", { type: "done" });

    expect(state.items[0]).toBe(completedImage);
  });

  it("keeps two generated images in their own transcript positions", () => {
    let state = event(emptyTranscript, "start-1", {
      type: "image_generation", call_id: "call-1", status: "in_progress",
    });
    state = event(state, "start-2", {
      type: "image_generation", call_id: "call-2", status: "in_progress",
    });
    state = event(state, "finish-2", {
      type: "image_generation", call_id: "call-2", status: "completed", attachment,
    });
    state = event(state, "finish-1", {
      type: "image_generation", call_id: "call-1", status: "completed", attachment: {
        ...attachment, id: "abcdefghijklmnopqrstuv0123456789", name: "second.png",
      },
    });

    expect(state.items).toHaveLength(2);
    expect(state.items.map((item) => item.callId)).toEqual(["call-1", "call-2"]);
    expect(state.items.map((item) => item.attachments?.[0]?.name)).toEqual(["second.png", "generated.png"]);
  });

  it("round-trips generated image attachments through the wire shape", () => {
    const live = event(emptyTranscript, "finish-1", {
      type: "image_generation", call_id: "call-1", status: "completed", attachment,
    }).items;
    const restored = fromWire(toWire(live));

    expect(restored).toHaveLength(1);
    expect(restored[0]).toMatchObject({ kind: "image", completed: true, isError: false, attachments: [attachment] });
  });

  it("restores a saved in-progress item as failed instead of leaving it generating", () => {
    const inProgress = event(emptyTranscript, "start-1", {
      type: "image_generation", call_id: "call-1", status: "in_progress",
    }).items;
    const restored = fromWire(toWire(inProgress));

    expect(restored[0]).toMatchObject({
      kind: "image", completed: true, isError: true, text: "Görsel oluşturulamadı.",
    });
    expect(restored[0]?.attachments).toBeUndefined();
  });
});

it("settles only the addressed approval card on the existing approval.decided event", () => {
  expect(isStreamEventAllowed("approval.decided")).toBe(true);
  let state = event(emptyTranscript, "first", { type: "approval_request", approval_id: "ap-first" });
  state = event(state, "second", { type: "approval_request", approval_id: "ap-second" });
  state = event(state, "decision", { type: "approval.decided", approval_id: "ap-first", decision: "auto" });
  expect(state.items).toHaveLength(2);
  expect(state.items[0].decision).toBe("auto");
  expect(state.items[1].decision).toBeUndefined();
});

it("keeps a user stop out of the error kind and drops the cancellation echo that follows it", () => {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "u", text: "hi" });
  state = event(state, "s", { type: "user_stopped" });
  state = event(state, "e", { type: "error", message: "context canceled" });
  expect(state.items.map((item) => item.kind)).toEqual(["user", "stopped"]);
  // A real failure in a later turn is still an error.
  state = transcriptReducer(state, { type: "user", id: "u2", text: "again" });
  state = event(state, "e2", { type: "error", message: "boom" });
  expect(state.items.at(-1)).toMatchObject({ kind: "error", text: "boom" });
  // The marker survives persistence, and a legacy saved stop is read back as one.
  expect(fromWire(toWire(state.items)).map((item) => item.kind)).toEqual(["user", "stopped", "user", "error"]);
  expect(fromWire([{ id: "x", kind: "error", text: "Yanıt akışı durduruldu." } as never])[0]).toMatchObject({ kind: "stopped" });
});
