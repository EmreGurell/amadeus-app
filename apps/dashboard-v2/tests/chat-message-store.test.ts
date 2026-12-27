import { describe, expect, it, vi } from "vitest";
import { commonPrefixLength, rememberLoadedMessages, saveMessages, type MessageSender, type SavedTranscripts } from "@/lib/chat-message-store";
import type { WireItem } from "@/lib/transcript";
import { emptyTranscript, fromWire, toWire, transcriptReducer } from "@/lib/transcript";

const item = (kind: string, text: string, id = `${kind}:${text}`): WireItem => ({
  id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null,
});

class Conflict extends Error {}
const isConflict = (error: unknown) => error instanceof Conflict;

// A backend that keeps rows and a head like the real one: every write returns the new head.
function backend(initial: WireItem[] = []) {
  let stored = [...initial];
  let lastId = initial.length ? 100 + initial.length : null;
  let nextId = 1000;
  const calls: Array<{ method: string; body: unknown }> = [];
  const head = () => ({ count: stored.length, last_id: lastId });
  const send = vi.fn<MessageSender>(async (method, _path, body) => {
    calls.push({ method, body });
    if (method === "GET") return { items: [...stored], ...head() };
    if (method === "PUT") {
      stored = [...(body as WireItem[])];
    } else {
      const patch = body as { from_seq: number; expected_count: number; expected_last_id: number | null; items: WireItem[] };
      if (patch.expected_count !== stored.length || patch.expected_last_id !== lastId) throw new Conflict("409");
      stored = [...stored.slice(0, patch.from_seq), ...patch.items];
    }
    lastId = stored.length ? nextId++ : null;
    return head();
  });
  return { send, calls, rows: () => stored, tamper: (rows: WireItem[]) => { stored = rows; lastId = nextId++; } };
}

const run = (saved: SavedTranscripts, server: ReturnType<typeof backend>, messages: WireItem[]) =>
  saveMessages({ sessionId: 7, messages, saved, send: server.send, isConflict });

describe("commonPrefixLength", () => {
  it("counts the leading lines two transcripts share", () => {
    expect(commonPrefixLength(["a", "b", "c"], ["a", "b", "x", "c"])).toBe(2);
    expect(commonPrefixLength([], ["a"])).toBe(0);
    expect(commonPrefixLength(["a"], ["a"])).toBe(1);
  });
});

describe("saveMessages", () => {
  const reopenedTool = () => {
    const tool = { ...item("tool", "", "loaded-tool"), tool: "read_file" };
    const loaded = [item("user", "base"), tool];
    const state = transcriptReducer({ ...emptyTranscript, items: fromWire(loaded) }, {
      type: "event", id: "result-event", event: { type: "tool_result", tool: "read_file", output: "local output" },
    });
    const saved: SavedTranscripts = new Map();
    rememberLoadedMessages(saved, 7, loaded);
    return { loaded, local: toWire(state.items), saved };
  };

  it("saves an in-place tool result after reopening a chat without a cached head", async () => {
    const { loaded, local, saved } = reopenedTool();
    const server = backend(loaded);
    await run(saved, server, local);
    expect(server.rows()[1]?.output).toBe("local output");
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH"]);
    expect(server.calls[1]?.body).toMatchObject({ from_seq: 1, expected_count: 2, expected_last_id: 102 });
  });

  it("keeps another client's edit of the same loaded item and reports the dropped local edit", async () => {
    const { loaded, local, saved } = reopenedTool();
    const remote = { ...loaded[1]!, output: "remote output" };
    const server = backend([loaded[0]!, remote]);
    await expect(run(saved, server, local)).rejects.toThrow("başka bir istemcide");
    expect(server.rows()[1]).toEqual(remote);
    // A later append must not reapply the local edit that already lost the conflict.
    await run(saved, server, [...local, item("text", "next")]);
    expect(server.rows()).toEqual([loaded[0], remote, item("text", "next")]);
    expect(server.calls.some((call) => call.method === "PUT")).toBe(false);
  });

  it("reports an edit with an unknown baseline after the first PATCH response is lost", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    const original = item("tool", "before", "lost-response-tool");
    const send = server.send.getMockImplementation()!;
    server.send.mockImplementationOnce((method, path, body) => send(method, path, body));
    server.send.mockImplementationOnce(async (method, path, body) => {
      await send(method, path, body);
      throw new Error("response lost");
    });
    await expect(run(saved, server, [original])).rejects.toThrow("response lost");
    expect(saved.size).toBe(0);
    expect(server.rows()).toEqual([original]);

    await expect(run(saved, server, [{ ...original, text: "after" }])).rejects.toThrow("yerel düzenleme kaydedilmedi");
    expect(server.rows()).toEqual([original]);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "GET"]);
  });

  it.each([false, true])("recognizes a committed edit after a lost response with a known baseline: %s", async (loadedBaseline) => {
    const { loaded, local } = reopenedTool();
    const saved: SavedTranscripts = new Map();
    const server = backend(loadedBaseline ? loaded : []);
    if (loadedBaseline) rememberLoadedMessages(saved, 7, loaded);
    const send = server.send.getMockImplementation()!;
    let lost = false;
    server.send.mockImplementation(async (method, path, body) => {
      const response = await send(method, path, body);
      if (method === "PATCH" && !lost) {
        lost = true;
        throw new Error("response lost");
      }
      if (method === "GET") {
        const snapshot = response as { items: WireItem[] };
        return { ...snapshot, items: snapshot.items.map((row) => ({ ...row, input: undefined })) };
      }
      return response;
    });
    await expect(run(saved, server, local)).rejects.toThrow("response lost");

    await expect(run(saved, server, local)).resolves.toBeUndefined();
    expect(server.rows()).toEqual(local);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "GET"]);
    expect(saved.get(7)?.mergeOnly).toBe(false);
    const calls = server.calls.length;
    await run(saved, server, local);
    expect(server.calls).toHaveLength(calls);
  });

  it("keeps a concurrent append and an in-place local tool result after reopening", async () => {
    const { loaded, local, saved } = reopenedTool();
    const remote = item("text", "remote append");
    const server = backend([...loaded, remote]);
    await run(saved, server, local);
    expect(server.rows().map((row) => row.id)).toEqual([...loaded, remote].map((row) => row.id));
    expect(server.rows()[1]?.output).toBe("local output");
    expect(server.calls[1]?.body).toMatchObject({ from_seq: 1, expected_count: 3, expected_last_id: 103 });
  });

  it("retains the loaded baseline when a writer appends between snapshot and patch", async () => {
    const { loaded, local, saved } = reopenedTool();
    const server = backend(loaded);
    const remote = item("text", "raced append");
    const send = server.send.getMockImplementation()!;
    let raced = false;
    server.send.mockImplementation(async (method, path, body) => {
      if (method === "PATCH" && !raced) {
        raced = true;
        server.tamper([...loaded, remote]);
      }
      return send(method, path, body);
    });
    await run(saved, server, local);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "GET", "PATCH"]);
    expect(server.rows()[1]?.output).toBe("local output");
    expect(server.rows()[2]).toEqual(remote);
    expect(server.calls.at(-1)?.body).toMatchObject({ expected_count: 3, expected_last_id: 1000 });
  });

  it("keeps the baseline after exhausting conflicts so a later retry can save its edit", async () => {
    const { loaded, local, saved } = reopenedTool();
    const server = backend(loaded);
    const send = server.send.getMockImplementation()!;
    server.send.mockImplementation(async (method, path, body) => {
      if (method === "PATCH") throw new Conflict("409");
      return send(method, path, body);
    });
    await expect(run(saved, server, local)).rejects.toThrow("3 denemede");
    expect(saved.get(7)?.mergeOnly).toBe(true);
    server.send.mockImplementation(send);
    await run(saved, server, local);
    expect(server.rows()[1]?.output).toBe("local output");
  });

  it("uses its first save as the baseline when a later incremental edit conflicts with an append", async () => {
    const { loaded, local } = reopenedTool();
    const saved: SavedTranscripts = new Map();
    const server = backend();
    await run(saved, server, loaded);
    const remote = item("text", "remote append");
    server.tamper([...loaded, remote]);
    await run(saved, server, local);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "PATCH", "GET", "PATCH"]);
    expect(server.rows()[1]?.output).toBe("local output");
    expect(server.rows()[2]).toEqual(remote);
  });

  it("sends the whole transcript the first time a chat is saved", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();

    await run(saved, server, [item("user", "a"), item("text", "b")]);

    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH"]);
    expect(saved.get(7)?.lines).toHaveLength(2);
  });

  it("then sends only what is new, however long the conversation is", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    const long = Array.from({ length: 300 }, (_, index) => item("text", `satır ${index} ${"x".repeat(100)}`));
    await run(saved, server, long);

    await run(saved, server, [...long, item("user", "yeni")]);

    const patch = server.calls[2]!;
    expect(patch.method).toBe("PATCH");
    expect((patch.body as { from_seq: number; items: WireItem[] }).from_seq).toBe(300);
    expect((patch.body as { items: WireItem[] }).items).toEqual([item("user", "yeni")]);
    expect(JSON.stringify(patch.body).length).toBeLessThan(500);
    expect(server.rows()).toHaveLength(301);
  });

  it("catches an item that was updated in place, because it is the first difference", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    await run(saved, server, [item("user", "a"), item("tool", "todo v1", "todo"), item("text", "b")]);

    await run(saved, server, [item("user", "a"), item("tool", "todo v2", "todo"), item("text", "b")]);

    expect((server.calls[2]!.body as { from_seq: number }).from_seq).toBe(1);
    expect(server.rows().map((row) => row.text)).toEqual(["a", "todo v2", "b"]);
  });

  it("sends nothing when nothing changed", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    const messages = [item("user", "a")];
    await run(saved, server, messages);

    await run(saved, server, [...messages]);

    expect(server.calls).toHaveLength(2);
  });

  it("removes a tail the transcript no longer has", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    await run(saved, server, [item("user", "a"), item("user", "oda güncellemesi")]);

    await run(saved, server, [item("user", "a")]);

    expect(server.rows().map((row) => row.text)).toEqual(["a"]);
    expect((server.calls[2]!.body as { items: WireItem[] }).items).toEqual([]);
  });

  it("keeps the server history when another writer changed the chat in between", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    await run(saved, server, [item("user", "a"), item("text", "b")]);
    server.tamper([item("user", "x"), item("text", "y")]); // same length, different history

    await run(saved, server, [item("user", "a"), item("text", "b"), item("user", "c")]);

    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "PATCH", "GET", "PATCH"]);
    expect(server.rows().map((row) => row.text)).toEqual(["x", "y", "a", "b", "c"]);
    await run(saved, server, [item("user", "a"), item("text", "b"), item("user", "c"), item("text", "d")]);
    expect(server.calls.at(-1)?.method).toBe("PATCH");
    expect(server.rows().map((row) => row.text)).toEqual(["x", "y", "a", "b", "c", "d"]);
  });

  it("does not forget what it knew when the request fails for another reason", async () => {
    const saved: SavedTranscripts = new Map();
    const server = backend();
    await run(saved, server, [item("user", "a")]);
    const before = saved.get(7);
    server.send.mockRejectedValueOnce(new Error("network down"));

    await expect(run(saved, server, [item("user", "a"), item("text", "b")])).rejects.toThrow("network down");

    expect(saved.get(7)).toBe(before);
    await run(saved, server, [item("user", "a"), item("text", "b")]);
    expect(server.rows().map((row) => row.text)).toEqual(["a", "b"]);
  });

  it("reads and merges an existing chat whose head is unknown", async () => {
    const base = item("user", "base");
    const remote = item("text", "remote");
    const local = item("text", "local");
    const server = backend([base, remote]);
    await run(new Map(), server, [base, local]);
    expect(server.rows()).toEqual([base, remote, local]);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH"]);
    expect(server.calls[1]?.body).toMatchObject({ from_seq: 2, expected_count: 2, expected_last_id: 102, items: [local] });
  });

  it("preserves both clients' messages in server order across interleaved saves", async () => {
    const a: SavedTranscripts = new Map();
    const b: SavedTranscripts = new Map();
    const base = item("user", "base");
    const first = item("text", "from A");
    const second = item("text", "from B");
    const third = item("text", "A again");
    const fourth = item("text", "B again");
    const server = backend();
    await run(a, server, [base]);
    await run(b, server, [base]);
    await run(b, server, [base, second]);
    await run(a, server, [base, first]);
    expect(server.rows()).toEqual([base, second, first]);
    await run(a, server, [base, first, third]);
    await run(b, server, [base, second, fourth]);
    expect(server.rows()).toEqual([base, second, first, third, fourth]);
    expect(server.calls.some((call) => call.method === "PUT")).toBe(false);
  });

  it("merges by stable id, retaining server edits and distinct items with the same text", async () => {
    const remote = item("tool", "server version", "same-id");
    const repeated = item("text", "same text", "server-id");
    const local = item("text", "same text", "local-id");
    const server = backend([remote, repeated]);
    await expect(run(new Map(), server, [item("tool", "stale version", "same-id"), local, local]))
      .rejects.toThrow("yerel düzenleme kaydedilmedi");
    expect(server.rows()).toEqual([remote, repeated, local]);
  });

  it("appends normally when the server is a prefix of the local transcript", async () => {
    const base = item("user", "base");
    const local = item("text", "local");
    const server = backend([base]);
    await run(new Map(), server, [base, local]);
    expect(server.rows()).toEqual([base, local]);
    expect(server.calls[1]?.body).toMatchObject({ from_seq: 1, expected_count: 1, items: [local] });
  });

  it("throws after three consecutive conflicts without changing the server transcript", async () => {
    const base = item("user", "base");
    const server = backend([base]);
    const saved: SavedTranscripts = new Map();
    const send = server.send.getMockImplementation()!;
    server.send.mockImplementation(async (method, path, body) => {
      if (method === "PATCH") throw new Conflict("409");
      return send(method, path, body);
    });
    await expect(run(saved, server, [base, item("text", "local")])).rejects.toThrow("3");
    expect(server.rows()).toEqual([base]);
    expect(server.send.mock.calls.map(([method]) => method)).toEqual(["GET", "PATCH", "GET", "PATCH", "GET", "PATCH"]);
    expect(saved.size).toBe(0);
  });

  it("treats omitted backend input as the local null default and keeps ordinary edits incremental", async () => {
    const base = item("user", "base");
    const tool = item("tool", "before", "tool-id");
    const server = backend([{ ...base, input: undefined }]);
    const saved: SavedTranscripts = new Map();
    await run(saved, server, [base, tool]);
    expect(saved.get(7)?.mergeOnly).toBe(false);
    await run(saved, server, [base, { ...tool, text: "after" }]);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "PATCH"]);
    expect(server.rows().map((row) => row.text)).toEqual(["base", "after"]);
  });

  it("reads a fresh snapshot on retry when a writer wins between the read and patch", async () => {
    const base = item("user", "base");
    const remote = item("text", "remote");
    const local = item("text", "local");
    const server = backend([base]);
    const send = server.send.getMockImplementation()!;
    let raced = false;
    server.send.mockImplementation(async (method, path, body) => {
      if (method === "PATCH" && !raced) {
        raced = true;
        server.tamper([base, remote]);
      }
      return send(method, path, body);
    });
    await run(new Map(), server, [base, local]);
    expect(server.rows()).toEqual([base, remote, local]);
    expect(server.calls.map((call) => call.method)).toEqual(["GET", "PATCH", "GET", "PATCH"]);
  });

  it("saves a fork's selected prefix to its new session without changing the parent", async () => {
    const base = item("user", "base");
    const parent = backend([base, item("text", "old answer")]);
    const fork = backend();
    await run(new Map(), fork, [base, item("user", "edited prompt"), item("text", "new answer")]);
    expect(fork.rows().map((row) => row.text)).toEqual(["base", "edited prompt", "new answer"]);
    expect(parent.rows().map((row) => row.text)).toEqual(["base", "old answer"]);
  });

  it("refuses to overwrite a backend that returns no snapshot head", async () => {
    const saved: SavedTranscripts = new Map();
    const send = vi.fn(async () => ({ status: "ok" }));

    await expect(saveMessages({ sessionId: 7, messages: [item("user", "a")], saved, send, isConflict }))
      .rejects.toThrow("başlığı");

    expect(send.mock.calls.map(([method]) => method)).toEqual(["GET"]);
    expect(saved.size).toBe(0);
  });

  it("remembers only the most recent chats", async () => {
    const saved: SavedTranscripts = new Map();
    for (let id = 1; id <= 12; id += 1) {
      const server = backend();
      await saveMessages({ sessionId: id, messages: [item("user", `chat ${id}`)], saved, send: server.send, isConflict });
    }

    expect(saved.size).toBe(8);
    expect([...saved.keys()]).toEqual([5, 6, 7, 8, 9, 10, 11, 12]);
  });
});
