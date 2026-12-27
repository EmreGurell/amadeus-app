import {
  compareProjection, decideHistorySource, projectJournalRows, readJournalItems, shadowReadHistory, MAX_READ_PAGES,
} from "@/lib/chat-journal-read";
import type { GatewayMeta } from "@/lib/gateway-compat";
import { resetSessionSlotsForTests, shellSession } from "@/lib/session-ref";
import { emptyTranscript, isMidTurnUser, toWire, transcriptReducer, type WireItem } from "@/lib/transcript";

const SECRET = "SECRET-BODY-TEXT-NEVER-LOGGED";

function wire(id: string, kind: string, text: string | null = SECRET, extra: Partial<WireItem> = {}): WireItem {
  return { id, kind, text, tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null, ...extra };
}

let seq = 0;
const base = { session_id: "chat-12", fence: 1, ts: 0 };
const row = (kind: string, extra: Record<string, unknown>, epoch = 1) => ({ ...base, epoch, seq: ++seq, kind, ...extra });
const epochRow = (reason = "session_created", epoch = 1) => row("epoch", { data: { reason } }, epoch);
const userRow = (cmid: string, text = SECRET, epoch = 1) => row("user_message", { client_message_id: cmid, turn_id: "t1", data: { text } }, epoch);
const itemRow = (itemId: string, revision: number, data: Record<string, unknown>, epoch = 1) =>
  row("item", { item_id: itemId, revision, turn_id: "t1", data }, epoch);

beforeEach(() => { seq = 0; resetSessionSlotsForTests(); });

describe("projectJournalRows", () => {
  it("takes the highest revision of an item and keeps it where it first appeared", () => {
    const rows = [
      epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:2", 1, { type: "text", status: "completed", text: "sel" }),
      itemRow("turn:t1:3", 1, { type: "tool_call", status: "running", tool: "Bash", call_id: "c1", input: { command: "ls" } }),
      itemRow("turn:t1:2", 2, { type: "text", status: "completed", text: "selam" }),
      itemRow("turn:t1:3", 2, { type: "tool_call", status: "completed", tool: "Bash", call_id: "c1", input: { command: "ls" }, output: "x" }),
    ];
    const items = projectJournalRows(rows);
    expect(items.map((item) => [item.id, item.kind])).toEqual([["u1", "user"], ["turn:t1:2", "text"], ["turn:t1:3", "tool"]]);
    expect(items[1].text).toBe("selam");
    expect(items[2]).toMatchObject({ tool: "Bash", input: { command: "ls" }, output: "x", is_error: false });
  });

  it("leaves out what a native request streamed before it was sent again (provider_retry, H3.1f-2)", () => {
    const rows = [
      epochRow(), userRow("u1", "say"),
      itemRow("turn:t1:2", 1, { type: "thinking", status: "completed", text: "plan" }),
      itemRow("turn:t1:3", 1, { type: "text", status: "completed", text: "1, 2" }),
      itemRow("turn:t1:2", 2, { type: "thinking", status: "canceled" }),
      itemRow("turn:t1:3", 2, { type: "text", status: "canceled" }),
      itemRow("turn:t1:4", 1, { type: "text", status: "completed", text: "1, 2, 3" }),
    ];
    expect(projectJournalRows(rows).map((item) => `${item.kind}:${item.text}`)).toEqual(["user:say", "text:1, 2, 3"]);
  });

  it("does not let a lower revision overwrite a higher one that arrived first", () => {
    const items = projectJournalRows([itemRow("i", 2, { type: "text", text: "new" }), itemRow("i", 1, { type: "text", text: "old" })]);
    expect(items.map((item) => item.text)).toEqual(["new"]);
  });

  it("leaves a running tool call without output so it renders as unfinished", () => {
    const [tool] = projectJournalRows([itemRow("i", 1, { type: "tool_call", status: "running", tool: "Bash" })]);
    expect(tool).toMatchObject({ kind: "tool", output: null, is_error: null });
  });

  it("marks an errored tool call", () => {
    const [tool] = projectJournalRows([itemRow("i", 2, { type: "tool_call", status: "error", tool: "Bash", output: "boom", is_error: true })]);
    expect(tool).toMatchObject({ output: "boom", is_error: true });
  });

  it("only projects the current epoch", () => {
    const rows = [epochRow("session_created", 1), userRow("old", "eski", 1), epochRow("legacy_import", 2), userRow("new", "yeni", 2),
      itemRow("legacy:turn:t9:2", 1, { type: "text", text: "yanıt" }, 2)];
    expect(projectJournalRows(rows).map((item) => item.id)).toEqual(["new", "turn:t9:2"]);
  });

  it("strips the legacy: prefix and falls back to it for user rows without a client_message_id", () => {
    const items = projectJournalRows([row("user_message", { item_id: "legacy:old-7", data: { text: "a" } })]);
    expect(items[0]).toMatchObject({ id: "old-7", kind: "user" });
  });

  it("turns error, stopped, image and legacy done items into their wire kinds", () => {
    const items = projectJournalRows([
      itemRow("e", 1, { type: "error", status: "error", message: "boom" }),
      itemRow("s", 1, { type: "stopped", text: "Durduruldu" }),
      itemRow("im", 1, { type: "image_generation", status: "canceled", text: "yok" }),
      itemRow("d", 1, { type: "done", cost_usd: 0.5, input_tokens: 3, output_tokens: 4 }),
    ]);
    expect(items.map((item) => item.kind)).toEqual(["error", "stopped", "image", "done"]);
    expect(items[0].text).toBe("boom");
    expect(items[3]).toMatchObject({ cost_usd: 0.5, input_tokens: 3, output_tokens: 4 });
  });

  it("turns a notice line that carries a notice_id into chat-core's user_notice item (H7.3a), and leaves the others as they were", () => {
    const items = projectJournalRows([
      itemRow("turn:t1:2", 1, { type: "fast_warning", status: "completed", text: "Derleme bitti", title: "Durum", notice_id: "ntc_1", at: "2026-12-09T10:00:00Z" }),
      itemRow("turn:t1:3", 1, { type: "fast_warning", status: "completed", text: "Testler bitti", notice_id: "ntc_2" }),
      itemRow("turn:t1:4", 1, { type: "fast_warning", status: "completed", text: "Hedef başladı: x" }),
    ]);
    expect(items.map((item) => item.kind)).toEqual(["user_notice", "user_notice", "fast_warning"]);
    expect(items[0]).toMatchObject({ id: "turn:t1:2", text: "Derleme bitti", input: { notice_id: "ntc_1", title: "Durum", at: "2026-12-09T10:00:00Z" } });
    expect(items[1]).toMatchObject({ text: "Testler bitti", input: { notice_id: "ntc_2" } });
    expect(items[1].input).not.toHaveProperty("title");
    expect(items[1].input).not.toHaveProperty("at");
    expect(items[2]).toMatchObject({ kind: "fast_warning", text: "Hedef başladı: x", input: null });
  });

  // H7.3c-2: internal/httpapi/chat_send_file.go journalUserFile writes the files as a notice line with a file_id.
  const SENT = { type: "fast_warning", status: "completed", text: "Dosya gönderildi: rapor.pdf (2 KB) - not", file_id: "fil_1",
    files: [{ attachment_id: "a1", name: "rapor.pdf", mime: "application/pdf", size: 2048 }], caption: "not", at: "2026-12-10T10:00:00Z" };

  it("turns a notice line that carries a file_id into chat-core's user_file item, the one toWire stores", () => {
    const [item] = projectJournalRows([itemRow("turn:t1:2", 1, SENT)]);
    const live = transcriptReducer(emptyTranscript, { type: "event", id: "turn:t1:2", event: { type: "user_file", id: "fil_1",
      files: SENT.files, caption: "not", at: "2026-12-10T10:00:00Z" } });
    expect(item).toEqual(toWire(live.items)[0]);
    const [bare] = projectJournalRows([itemRow("turn:t1:3", 1, { ...SENT, caption: undefined, at: undefined })]);
    expect(bare).toMatchObject({ kind: "user_file", text: null, input: { file_id: "fil_1" } });
    expect(bare.input).not.toHaveProperty("caption");
    expect(bare.input).not.toHaveProperty("at");
  });

  it("a file_id line with no readable file stays the notice line it is", () => {
    for (const files of [undefined, [], "x", [null, { attachment_id: "a1" }]]) {
      expect(projectJournalRows([itemRow("turn:t1:2", 1, { ...SENT, files })])).toMatchObject([{ kind: "fast_warning", text: SENT.text }]);
    }
  });

  it("catching up on a turn takes files handed to the person, and reports a line whose files are damaged", () => {
    const skipsOf = (data: Record<string, unknown>) => {
      const skips: { reason: string; known: boolean }[] = [];
      const items = projectJournalRows([itemRow("turn:t1:2", 1, data)], { turnId: "t1", onSkip: (skip) => skips.push(skip) });
      return { kinds: items.map((item) => item.kind), skips: skips.map((skip) => [skip.reason, skip.known]) };
    };
    expect(skipsOf(SENT)).toEqual({ kinds: ["user_file"], skips: [] });
    for (const damaged of [{ files: "x" }, { files: [null] }, { files: [{ ...SENT.files[0], size: "2" }] }, { files: undefined }, { files: [] },
      { file_id: 5 }, { caption: {} }]) {
      expect(skipsOf({ ...SENT, ...damaged }).skips, JSON.stringify(damaged)).toEqual([["bad_data", false]]);
    }
  });

  // H7.3d-2: internal/httpapi/chat_artifact.go journalUserArtifact writes a page as a notice line with an artifact_id.
  const PAGE = { type: "fast_warning", status: "completed", text: "Artifact hazır: Rapor (sürüm 2)", title: "Rapor",
    artifact_id: "art_0123456789abcdef", version: 2, publish_id: "uar_1", attachment_id: "a".repeat(32), size: 2048, at: "2026-12-10T10:00:00Z" };

  it("turns a notice line that carries an artifact_id into chat-core's user_artifact item, the one toWire stores", () => {
    const live = transcriptReducer(emptyTranscript, { type: "event", id: "turn:t1:2", event: { type: "user_artifact", id: "uar_1",
      artifact_id: PAGE.artifact_id, version: 2, title: "Rapor", attachment_id: PAGE.attachment_id, size: 2048, at: PAGE.at } });
    expect(live.items).toHaveLength(1);
    expect(projectJournalRows([itemRow("turn:t1:2", 1, PAGE)])).toEqual(toWire(live.items));
  });

  it("an artifact line that does not name a version and its page stays the notice line it is, and catching up reports it", () => {
    const skips: string[] = [];
    for (const damaged of [{ artifact_id: "art_1" }, { version: undefined }, { version: 51 }, { version: "2" }, { attachment_id: "a1" },
      { attachment_id: undefined }, { size: 0 }, { size: 2 * 1024 * 1024 + 1 }, { title: "" }, { artifact_id: 5 }]) {
      const rows = [itemRow("turn:t1:2", 1, { ...PAGE, ...damaged })];
      expect(projectJournalRows(rows), JSON.stringify(damaged)).toMatchObject([{ kind: "fast_warning", text: PAGE.text }]);
      skips.length = 0;
      projectJournalRows(rows, { turnId: "t1", onSkip: (skip) => skips.push(`${skip.reason}:${skip.known}`) });
      expect(skips, JSON.stringify(damaged)).toEqual(["bad_data:false"]);
    }
    skips.length = 0;
    expect(projectJournalRows([itemRow("turn:t1:2", 1, PAGE)], { turnId: "t1", onSkip: (skip) => skips.push(skip.reason) }))
      .toMatchObject([{ kind: "user_artifact" }]);
    expect(skips).toEqual([]);
  });

  it("turns a done terminal into a done item that keeps the turn id prefix", () => {
    const items = projectJournalRows([
      row("terminal", { turn_id: "t1", data: { reason: "done", input_tokens: 1, output_tokens: 2, cost_usd: 0.1 } }),
      row("terminal", { turn_id: "t2", data: { reason: "error" } }),
      row("terminal", { turn_id: "t3", data: { reason: "interrupted" } }),
    ]);
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({ kind: "done", id: "turn:t1:done", cost_usd: 0.1 });
  });

  it("carries the done terminal's context numbers and compact items in the wire input, as the backend stores them", () => {
    const items = projectJournalRows([
      itemRow("turn:t1:2", 1, { type: "compact", status: "completed", compact_trigger: "auto", pre_tokens: 152000, post_tokens: 31000 }),
      itemRow("turn:t1:3", 1, { type: "compact", status: "completed" }),
      itemRow("turn:t1:4", 1, { type: "compact", compact_trigger: "later", pre_tokens: "x", post_tokens: -1 }),
      row("terminal", { turn_id: "t1", data: { reason: "done", input_tokens: 1, output_tokens: 2, context_tokens: 31000, context_window: 200000 } }),
      row("terminal", { turn_id: "t2", data: { reason: "done", context_tokens: 31000 } }),
      itemRow("legacy:turn:t3:9", 1, { type: "done", context_tokens: 500, context_window: 1000 }),
    ]);
    expect(items.map((item) => item.kind)).toEqual(["compact", "compact", "compact", "done", "done", "done"]);
    expect(items[0].input).toEqual({ compact_trigger: "auto", pre_tokens: 152000, post_tokens: 31000 });
    expect(items[1].input).toBeNull();
    expect(items[2].input).toBeNull();
    expect(items[3].input).toEqual({ context_tokens: 31000, context_window: 200000 });
    expect(items[4].input).toBeNull(); // half a report is no report
    expect(items[5].input).toEqual({ context_tokens: 500, context_window: 1000 });
  });

  it("carries the done terminal's context breakdown in the same shape toWire stores", () => {
    const breakdown = { source: "codex", categories: [{ id: "cached_input", kind: "used", tokens: 4000 },
      { id: "new_input", kind: "used", tokens: -3 }, { id: "free_space", kind: "free", tokens: 196000 }] };
    const items = projectJournalRows([
      row("terminal", { turn_id: "t1", data: { reason: "done", context_tokens: 4000, context_window: 200000, context_breakdown: breakdown } }),
      row("terminal", { turn_id: "t2", data: { reason: "done", context_breakdown: "bad" } }),
    ]);
    expect(items[0].input).toEqual({ context_tokens: 4000, context_window: 200000, context_breakdown: {
      source: "codex", categories: [{ id: "cached_input", kind: "used", tokens: 4000 }, { id: "free_space", kind: "free", tokens: 196000 }] } });
    expect(items[1].input).toBeNull();
  });

  it("shows a stopped turn as one Durduruldu item and drops that turn's cancel error", () => {
    const items = projectJournalRows([
      row("user_message", { turn_id: "t1", client_message_id: "u1", data: { text: "say" } }),
      itemRow("turn:t1:1", 1, { type: "text", status: "completed", text: "1" }),
      row("item", { turn_id: "t1", item_id: "turn:t1:2", revision: 1, data: { type: "error", status: "error", message: "context canceled" } }),
      row("terminal", { turn_id: "t1", data: { reason: "stopped" } }),
    ]);
    expect(items.map((item) => item.kind)).toEqual(["user", "text", "stopped"]);
    expect(items[2]).toMatchObject({ id: "turn:t1:stopped", text: "Durduruldu" });
  });

  it("keeps a cancel-looking error of a turn that was not stopped, and other errors of a stopped turn", () => {
    const items = projectJournalRows([
      row("item", { turn_id: "t1", item_id: "e1", revision: 1, data: { type: "error", status: "error", message: "context canceled" } }),
      row("item", { turn_id: "t2", item_id: "e2", revision: 1, data: { type: "error", status: "error", message: "model yok" } }),
      row("terminal", { turn_id: "t2", data: { reason: "stopped" } }),
    ]);
    expect(items.map((item) => `${item.kind}:${item.text ?? ""}`)).toEqual(["error:context canceled", "error:model yok", "stopped:Durduruldu"]);
  });

  it("skips approval, waiting_account, session, gap and unknown kinds and fields without throwing", () => {
    const items = projectJournalRows([
      epochRow(),
      itemRow("a", 1, { type: "approval", status: "pending" }),
      itemRow("w", 1, { type: "waiting_account" }),
      itemRow("s", 1, { type: "session", cli_session_id: "x" }),
      itemRow("f", 1, { type: "future_type", whatever: [1, 2] }),
      row("gap", { data: { dropped: 3 } }),
      row("future_kind", { data: {} }),
      row("item", { item_id: "bad", revision: "x", data: "not an object" }),
      null as never, 7 as never, "x" as never, { kind: "item" } as never,
      itemRow("ok", 1, { type: "text", text: "kalır", extra_field: { deep: true } }),
    ]);
    expect(items.map((item) => item.id)).toEqual(["ok"]);
  });

  it("keeps cut text as it came, without throwing", () => {
    const [item] = projectJournalRows([itemRow("t", 1, { type: "text", text: "kesil", truncated: true })]);
    expect(item.text).toBe("kesil");
  });

  it("is empty for anything that is not a row list", () => {
    expect(projectJournalRows(undefined)).toEqual([]);
    expect(projectJournalRows({ rows: [] })).toEqual([]);
    expect(projectJournalRows([])).toEqual([]);
  });
});

describe("readJournalItems", () => {
  const ok = (rows: object[], extra: Record<string, unknown> = {}) => ({ ok: true, epoch: 1, rows, next: { epoch: 1, seq: 0 }, has_more: false, last_seq: 0, ...extra });

  it("follows the cursor until the gateway says there is no more", async () => {
    const r = [epochRow(), userRow("u1"), itemRow("a", 1, { type: "text", text: "x" })];
    const urls: string[] = [];
    const send = vi.fn(async (_m: string, path: string) => {
      urls.push(path);
      if (urls.length === 1) return ok(r.slice(0, 2), { next: { epoch: 1, seq: r[1].seq }, has_more: true });
      return ok(r.slice(2));
    });
    const rows = await readJournalItems(send, "chat-12");
    expect(rows).toEqual(r);
    expect(urls[0]).toBe("/v1/chat/conversations/chat-12/items?epoch=0&after_seq=0&limit=500");
    expect(urls[1]).toBe(`/v1/chat/conversations/chat-12/items?epoch=1&after_seq=${r[1].seq}&limit=500`);
  });

  it("also understands next_seq / more", async () => {
    const send = vi.fn()
      .mockResolvedValueOnce({ ok: true, epoch: 2, rows: [epochRow("x", 2)], next_seq: 5, more: true })
      .mockResolvedValueOnce({ ok: true, epoch: 2, rows: [], next_seq: 5, more: false });
    expect(await readJournalItems(send, "c")).toHaveLength(1);
    expect(send.mock.calls[1][1]).toContain("epoch=2&after_seq=5");
  });

  it("retries once from the start after a reset, then gives up", async () => {
    const reset = { ok: false, session_id: "chat-12", reset: { reason: "cursor_compacted", epoch: 1, first_seq: 3, last_seq: 9 } };
    const first = vi.fn()
      .mockResolvedValueOnce(ok([epochRow()], { has_more: true, next: { epoch: 1, seq: 4 } }))
      .mockResolvedValueOnce(reset)
      .mockResolvedValueOnce(ok([userRow("u9")], { epoch: 2 }));
    const rows = await readJournalItems(first, "c");
    expect(rows).toHaveLength(1);
    expect(first.mock.calls[2][1]).toContain("epoch=0&after_seq=0");

    const always = vi.fn().mockResolvedValue(reset);
    expect(await readJournalItems(always, "c")).toBeNull();
    expect(always).toHaveBeenCalledTimes(2);
  });

  it("treats an epoch change between pages as a reset", async () => {
    const send = vi.fn()
      .mockResolvedValueOnce(ok([epochRow()], { has_more: true, next: { epoch: 1, seq: 1 } }))
      .mockResolvedValueOnce(ok([epochRow("legacy_import", 2)], { epoch: 2 }))
      .mockResolvedValueOnce(ok([epochRow("legacy_import", 2)], { epoch: 2 }));
    const rows = await readJournalItems(send, "c");
    expect(rows).toHaveLength(1);
    expect(send.mock.calls[2][1]).toContain("epoch=0&after_seq=0");
  });

  it("is null when the page cap is hit or the cursor does not advance", async () => {
    const endless = vi.fn(async () => ok([epochRow()], { has_more: true, next: { epoch: 1, seq: seq + 1000 + Math.random() } }));
    expect(await readJournalItems(endless, "c")).toBeNull();
    expect(endless).toHaveBeenCalledTimes(MAX_READ_PAGES);
    const stuck = vi.fn(async () => ok([], { has_more: true, next: { epoch: 1, seq: 0 } }));
    expect(await readJournalItems(stuck, "c")).toBeNull();
  });

  it("is null on an answer it cannot read", async () => {
    expect(await readJournalItems(async () => "nope", "c")).toBeNull();
    expect(await readJournalItems(async () => null, "c")).toBeNull();
  });
});

describe("compareProjection", () => {
  const history = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam"), wire("turn:t1:3", "done", null, { cost_usd: 0.1 })];

  it("matches done items by turn prefix and stopped items by kind, since the journal cannot reproduce those ids", () => {
    const backend = [wire("u1", "user", "a"), wire("turn:t1:9", "done", null), wire("random-1", "stopped", "Durduruldu")];
    const projected = [wire("u1", "user", "a"), wire("turn:t1:done", "done", null), wire("turn:t1:stopped", "stopped", "Durduruldu")];
    expect(compareProjection(backend, projected).equal).toBe(true);
    const otherTurn = [projected[0], wire("turn:t2:done", "done", null), projected[2]];
    expect(compareProjection(backend, otherTurn)).toMatchObject({ equal: false, firstDiff: { index: 1, field: "id" } });
  });

  it("is equal for the same ids, kinds and text lengths, ignoring approvals and waiting markers", () => {
    const backend = [history[0], wire("a1", "approval"), history[1], wire("w1", "waiting_account"), history[2]];
    expect(compareProjection(backend, history.map((item) => ({ ...item })))).toEqual({ equal: true, counts: { backend: 3, projected: 3 } });
  });

  it("treats room_update as a user message (the journal cannot tell them apart)", () => {
    expect(compareProjection([wire("r1", "room_update", "x")], [wire("r1", "user", "y")]).equal).toBe(true);
  });

  it("reports the first difference by position and field, never by content", () => {
    expect(compareProjection(history, [history[0], wire("turn:t1:2", "thinking", "selam"), history[2]]).firstDiff).toEqual({ index: 1, field: "kind" });
    expect(compareProjection(history, [history[0], wire("turn:t2:2", "text", "selam"), history[2]]).firstDiff).toEqual({ index: 1, field: "id" });
    expect(compareProjection(history, [history[0], wire("turn:t1:9", "text", "selam"), history[2]]).equal).toBe(true); // son ek serbest
    expect(compareProjection(history, [history[0], wire("turn:t1:2", "text", "sel"), history[2]]).firstDiff).toEqual({ index: 1, field: "text_length" });
    const missing = compareProjection(history, history.slice(0, 2));
    expect(missing).toEqual({ equal: false, counts: { backend: 3, projected: 2 }, firstDiff: { index: 2, field: "count" } });
  });

  it("does not echo the text anywhere in the result", () => {
    const result = compareProjection([wire("a", "text", SECRET)], [wire("a", "text", "kısa")]);
    expect(JSON.stringify(result)).not.toContain(SECRET);
  });
});

describe("shadowReadHistory", () => {
  const meta = (capabilities: string[]): GatewayMeta => ({ apiVersion: 1, minClientApi: 1, capabilities, gatewayVersion: "x" });
  const withJournal = meta(["chat.stream", "chat.journal"]);
  const history = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam")];
  const journalPage = (rows: object[]) => ({ ok: true, epoch: 1, rows, next: { epoch: 1, seq: 9 }, has_more: false, last_seq: 9 });
  const matchingRows = () => [epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "text", text: "selam" })];

  function setup(overrides: Partial<Parameters<typeof shadowReadHistory>[0]> = {}, answer: unknown = journalPage(matchingRows())) {
    const calls: string[] = [];
    const logs: string[] = [];
    const send = async (method: string, path: string) => { calls.push(`${method} ${path}`); if (answer instanceof Error) throw answer; return answer; };
    const args = { sessionId: 12, items: history, meta: withJournal, isTurnActive: () => false, enabled: true,
      send, log: (message: string) => logs.push(message), attempted: new Set<number>(), ...overrides };
    return { args, calls, logs };
  }

  it("reads and logs one content-free line when the journal matches", async () => {
    const { args, calls, logs } = setup();
    expect(await shadowReadHistory(args)).toBe("equal");
    expect(calls).toHaveLength(1);
    expect(logs).toEqual(["Defter gölge okuması: eşit (backend 2, defter 2)."]);
    expect(logs.join("")).not.toContain("merhaba");
  });

  it("logs the position and field of a difference, not the content", async () => {
    const { args, logs } = setup({}, journalPage([epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "text", text: SECRET })]));
    expect(await shadowReadHistory(args)).toBe("different");
    expect(logs).toEqual(["Defter gölge okuması: fark (backend 2, defter 2, ilk fark #1 text_length)."]);
    expect(logs.join("")).not.toContain(SECRET);
  });

  it("does nothing unless enabled", async () => {
    const { args, calls } = setup({ enabled: false });
    expect(await shadowReadHistory(args)).toBe("disabled");
    expect(calls).toEqual([]);
  });

  it("does nothing without the chat.journal capability or without meta", async () => {
    for (const m of [meta(["chat.stream"]), null]) {
      const { args, calls } = setup({ meta: m });
      expect(await shadowReadHistory(args)).toBe("no_capability");
      expect(calls).toEqual([]);
    }
  });

  it("does nothing for a chat on a registered server", async () => {
    const remote = shellSession("srv1", { id: 12 } as never).id;
    const { args, calls } = setup({ sessionId: remote });
    expect(await shadowReadHistory(args)).toBe("remote");
    expect(calls).toEqual([]);
  });

  it("does nothing while a turn is active, and does not use up the attempt", async () => {
    const { args, calls } = setup({ isTurnActive: () => true });
    expect(await shadowReadHistory(args)).toBe("turn_active");
    expect(calls).toEqual([]);
    expect(args.attempted.has(12)).toBe(false);
  });

  it("drops a read that a turn started during, and lets the chat be retried", async () => {
    let active = false;
    const { args, logs } = setup({ isTurnActive: () => active });
    const inner = args.send;
    args.send = async (method: "GET" | "POST", path: string) => { active = true; return inner(method, path); };
    expect(await shadowReadHistory(args)).toBe("turn_active");
    expect(args.attempted.has(12)).toBe(false);
    expect(logs).toEqual([]);
  });

  it("runs once per chat per session", async () => {
    const { args, calls } = setup();
    expect(await shadowReadHistory(args)).toBe("equal");
    expect(await shadowReadHistory(args)).toBe("already_attempted");
    expect(calls).toHaveLength(1);
  });

  it("never throws: a failing send, a throwing log, a throwing meta and an unreadable journal all end as outcomes", async () => {
    const failing = setup({}, Object.assign(new Error(`${SECRET} detail`), { status: 503 }));
    expect(await shadowReadHistory(failing.args)).toBe("failed");
    expect(failing.logs).toEqual(["Defter gölge okuması başarısız (503)."]);
    expect(failing.logs.join("")).not.toContain(SECRET);

    const network = setup({}, new Error("offline"));
    expect(await shadowReadHistory(network.args)).toBe("failed");
    expect(network.logs).toEqual(["Defter gölge okuması başarısız (ağ)."]);

    const noisy = setup({ log: () => { throw new Error("log kırık"); } });
    expect(await shadowReadHistory(noisy.args)).toBe("equal");

    const hostile = setup({ meta: { get capabilities(): string[] { throw new Error("meta kırık"); } } as unknown as GatewayMeta });
    expect(await shadowReadHistory(hostile.args)).toBe("failed");

    const unreadable = setup({}, "garbage");
    expect(await shadowReadHistory(unreadable.args)).toBe("unreadable");
    expect(unreadable.logs).toEqual(["Defter gölge okuması: defter okunamadı."]);
  });
});

describe("decideHistorySource", () => {
  const meta = (capabilities: string[]): GatewayMeta => ({ apiVersion: 1, minClientApi: 1, capabilities, gatewayVersion: "x" });
  const withJournal = meta(["chat.stream", "chat.journal"]);
  const history = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam")];
  const journalPage = (rows: object[]) => ({ ok: true, epoch: 1, rows, next: { epoch: 1, seq: 99 }, has_more: false, last_seq: 99 });
  const matchingRows = () => [epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "text", text: "selam" })];

  function setup(overrides: Partial<Parameters<typeof decideHistorySource>[0]> = {}, answer: unknown = journalPage(matchingRows())) {
    const calls: string[] = [];
    const logs: string[] = [];
    const send = async (method: string, path: string) => { calls.push(`${method} ${path}`); if (answer instanceof Error) throw answer; return answer; };
    const args = { sessionId: 12, items: history, meta: withJournal, isTurnActive: () => false, enabled: true,
      send, log: (message: string) => logs.push(message), ...overrides };
    return { args, calls, logs };
  }
  async function expectBackend(reason: string, overrides: Parameters<typeof setup>[0] = {}, answer?: unknown) {
    const { args, logs } = setup(overrides, answer);
    const decision = await decideHistorySource(args);
    expect(decision).toMatchObject({ source: "backend", reason });
    expect(decision.items).toBe(args.items);
    expect(logs.join("")).not.toContain(SECRET);
    return { ...decision, logs };
  }

  it("falls back for disabled, missing capability and remote chats without reading", async () => {
    const off = setup({ enabled: false });
    expect((await decideHistorySource(off.args)).reason).toBe("disabled");
    for (const m of [meta(["chat.stream"]), null]) {
      const none = setup({ meta: m });
      expect((await decideHistorySource(none.args)).reason).toBe("no_capability");
      expect(none.calls).toEqual([]);
    }
    const remote = setup({ sessionId: shellSession("srv1", { id: 12 } as never).id });
    expect((await decideHistorySource(remote.args)).reason).toBe("remote");
    expect(remote.calls).toEqual([]);
    expect(off.calls).toEqual([]);
  });

  it("falls back while a turn is active, both before and during the read", async () => {
    const early = setup({ isTurnActive: () => true });
    expect((await decideHistorySource(early.args)).reason).toBe("turn_active");
    expect(early.calls).toEqual([]);
    let active = false;
    const late = setup({ isTurnActive: () => active });
    const inner = late.args.send;
    late.args.send = async (method: "GET" | "POST", path: string) => { active = true; return inner(method, path); };
    expect((await decideHistorySource(late.args)).reason).toBe("turn_active");
  });

  it("falls back on a failing or unreadable journal and logs only the failure class", async () => {
    const failed = await expectBackend("failed", {}, Object.assign(new Error(`${SECRET} detail`), { status: 503 }));
    expect(failed.logs).toEqual(["Defter okuması başarısız (503)."]);
    await expectBackend("unreadable", {}, "garbage");
  });

  it("falls back on an empty projection, also when the backend is empty too", async () => {
    await expectBackend("empty", {}, journalPage([epochRow()]));
    await expectBackend("empty", { items: [] }, journalPage([epochRow()]));
  });

  it("does not trust backend items the backend should never store (approval, waiting_account)", async () => {
    for (const extra of [wire("a1", "approval"), wire("w1", "waiting_account")]) {
      await expectBackend("unproven", { items: [...history, extra] });
    }
  });

  it("does not trust journal rows that are truncated or of a future type; tool_call and approval rows are trusted", async () => {
    const withRow = (data: Record<string, unknown>) => journalPage([...matchingRows(), itemRow("turn:t1:3", 1, data)]);
    await expectBackend("unproven", {}, withRow({ type: "text", text: "uzun", truncated: true }));
    await expectBackend("unproven", {}, withRow({ type: "tool_call", status: "completed", tool: "Bash", output: "x", truncated: true }));
    await expectBackend("unproven", {}, withRow({ type: "gelecek_tur" }));
    expect((await decideHistorySource(setup({}, withRow({ type: "approval", status: "pending" })).args)).source).toBe("journal");
  });

  it("draws a tool turn whose backend ids drift from the journal counter, keeping the backend ids", async () => {
    const toolOut = { tool: "Bash", input: { b: 2, a: 1 }, output: "ok", is_error: false };
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "bir"), wire("turn:t1:3", "tool", null, toolOut),
      wire("turn:t1:6", "tool", null, { ...toolOut, input: null, output: null, is_error: null }),
      wire("turn:t1:8", "text", "iki"), wire("turn:t1:9", "done", null, { cost_usd: 0.1 })];
    const rows = (extra: Record<string, unknown> = {}) => journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:2", 1, { type: "text", text: "bir" }),
      itemRow("turn:t1:3", 2, { type: "tool_call", status: "completed", tool: "Bash", input: { a: 1, b: 2 }, output: "ok" }),
      itemRow("turn:t1:5", 2, { type: "tool_call", status: "running", tool: "Bash", ...extra }),
      itemRow("turn:t1:6", 1, { type: "text", text: "iki" }),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: 0.1 } })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows()).args);
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
  });

  it("falls back when a tool's input, output, error flag, name or turn prefix differs", async () => {
    const tool = { tool: "Bash", input: { command: "ls" }, output: "ok", is_error: false };
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "tool", null, tool)];
    const rows = (data: Record<string, unknown>, id = "turn:t1:2") => journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow(id, 1, { type: "tool_call", status: "completed", tool: "Bash", input: { command: "ls" }, output: "ok", ...data })]);
    expect((await decideHistorySource(setup({ items: backend }, rows({})).args)).source).toBe("journal");
    await expectBackend("different", { items: backend }, rows({ input: { command: "pwd" } }));
    await expectBackend("different", { items: backend }, rows({ output: "okk" }));
    await expectBackend("different", { items: backend }, rows({ status: "error" }));
    await expectBackend("different", { items: backend }, rows({ tool: "Read" }));
    await expectBackend("different", { items: backend }, rows({}, "turn:t2:2"));
  });

  it("tolerates float noise in the cost (real data: 0.025461 vs 0.025460999999999998) and draws the backend's value", async () => {
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam"),
      wire("turn:t1:5", "done", null, { cost_usd: 0.025461, input_tokens: 10, output_tokens: 20 })];
    const rows = (cost: number, input = 10) => journalPage([...matchingRows(),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: cost, input_tokens: input, output_tokens: 20 } })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows(0.025460999999999998)).args);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items[2]).toMatchObject({ cost_usd: 0.025461, input_tokens: 10, output_tokens: 20 });
    await expectBackend("different", { items: backend }, rows(0.025462)); // gerçek fark hâlâ fark
    await expectBackend("different", { items: backend }, rows(0.025461, 11));
  });

  it("keeps the backend's is_error on drawn items: null on a successful tool, false on an image", async () => {
    const backend = [wire("u1", "user", "merhaba"),
      wire("turn:t1:2", "tool", null, { tool: "Bash", input: { command: "ls" }, output: "ok", is_error: null }),
      wire("turn:t1:5", "image", "", { is_error: false, attachments: [{ id: "i1", name: "a.png", kind: "image", mime: "image/png", size: 1 }] as never })];
    const rows = journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:2", 1, { type: "tool_call", status: "completed", tool: "Bash", input: { command: "ls" }, output: "ok", is_error: false }),
      itemRow("turn:t1:3", 1, { type: "image_generation", status: "completed", attachment_id: "i1", attachment_name: "a.png", attachment_mime: "image/png" })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows).args);
    expect(decision.source).toBe("journal");
    // Kayıt yolu satırları `is_error ?? null` ile normalize eder: çizilen satırlar taban çizgisiyle aynı olmalı.
    expect(decision.items.map((item) => item.is_error ?? null)).toEqual(backend.map((item) => item.is_error ?? null));
    // Gerçek hata ise (true) iki tarafta da eşit olmalı.
    const failed = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "tool", null, { tool: "Bash", input: { command: "ls" }, output: "ok", is_error: true })];
    const failedRows = journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:2", 1, { type: "tool_call", status: "completed", tool: "Bash", input: { command: "ls" }, output: "ok", is_error: false })]);
    await expectBackend("different", { items: failed }, failedRows);
  });

  it("draws rows identical to the backend baseline after the save path's normalization (no phantom local edits)", async () => {
    const baseline = (item: WireItem) => JSON.stringify({ id: item.id, kind: item.kind, text: item.text ?? null, tool: item.tool ?? null,
      input: item.input ?? null, output: item.output ?? null, is_error: item.is_error ?? null, cost_usd: item.cost_usd ?? null,
      input_tokens: item.input_tokens ?? null, output_tokens: item.output_tokens ?? null, attachments: item.attachments });
    const file = { id: "f1", name: "n.txt", kind: "text", mime: "text/plain", size: 5 };
    const image = { id: "i1", name: "a.png", kind: "image", mime: "image/png", size: 73, width: 2, height: 2 };
    const backend = [
      wire("u1", "user", "merhaba", { attachments: [file] as never }),
      wire("turn:t1:2", "thinking", "düşün"), wire("turn:t1:3", "text", "bakıyorum"),
      wire("turn:t1:4", "tool", null, { tool: "Bash", input: { command: "ls" }, output: "ok", is_error: null }),
      wire("turn:t1:6", "tool", null, { tool: "Bash", input: { command: "x" }, output: "hata", is_error: true }),
      wire("turn:t1:8", "image", "", { is_error: false, attachments: [image] as never }),
      wire("turn:t1:9", "done", null, { cost_usd: 0.25, input_tokens: 3, output_tokens: 4 }),
      wire("r1", "room_update", "oda", { input: { room: "r" } }),
      wire("turn:t2:2", "text", "tamam"), wire("turn:t2:3", "done", null),
    ];
    const rows = journalPage([epochRow(),
      row("user_message", { client_message_id: "u1", data: { text: "merhaba", attachment_ids: ["f1"] } }),
      itemRow("turn:t1:2", 1, { type: "thinking", status: "completed", text: "düşün" }),
      itemRow("turn:t1:3", 1, { type: "text", status: "completed", text: "bakıyorum" }),
      itemRow("turn:t1:4", 1, { type: "tool_call", status: "completed", tool: "Bash", input: { command: "ls" }, output: "ok", is_error: false }),
      itemRow("turn:t1:5", 1, { type: "tool_call", status: "error", tool: "Bash", input: { command: "x" }, output: "hata", is_error: true }),
      itemRow("turn:t1:6", 1, { type: "image_generation", status: "completed", attachment_id: "i1", attachment_name: "a.png", attachment_mime: "image/png" }),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: 0.25, input_tokens: 3, output_tokens: 4 } }),
      userRow("r1", "oda"),
      itemRow("turn:t2:2", 1, { type: "text", status: "completed", text: "tamam" }),
      row("terminal", { turn_id: "t2", data: { reason: "done" } })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows).args);
    expect([decision.source, decision.reason]).toEqual(["journal", "journal"]);
    expect(decision.items.map(baseline)).toEqual(backend.map(baseline));
  });

  it("draws an image turn with the backend attachment (size, width, height) and falls back on another attachment id", async () => {
    const attachment = { id: "img1", name: "a.png", kind: "image", mime: "image/png", size: 123, width: 4, height: 5 };
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:4", "image", "", { attachments: [attachment] as never })];
    const rows = (attachmentId: string) => journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:3", 1, { type: "image_generation", status: "completed", attachment_id: attachmentId, attachment_name: "a.png", attachment_mime: "image/png" })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows("img1")).args);
    expect(decision).toMatchObject({ source: "journal" });
    expect(decision.items[1]).toMatchObject({ id: "turn:t1:4", kind: "image", attachments: [attachment] });
    await expectBackend("different", { items: backend }, rows("img2"));
  });

  it("draws files handed to the person from the journal with the backend's row, and falls back on other files", async () => {
    const attachments = [{ id: "a1", name: "rapor.pdf", kind: "pdf", mime: "application/pdf", size: 2048 }];
    const input = { file_id: "fil_1", caption: "not", at: "2026-12-10T10:00:00Z", _amadeusTurn: { id: "t1", seq: 3 } };
    const backend = [...history, wire("turn:t1:3", "user_file", null, { input, attachments: attachments as never })];
    const rows = (id: string) => journalPage([...matchingRows(), itemRow("turn:t1:3", 1, { type: "fast_warning", status: "completed",
      text: "Dosya gönderildi: rapor.pdf (2 KB) - not", file_id: "fil_1", caption: "not", at: "2026-12-10T10:00:00Z",
      files: [{ attachment_id: id, name: "rapor.pdf", mime: "application/pdf", size: 2048 }] })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows("a1")).args);
    expect(decision).toMatchObject({ source: "journal" });
    expect(decision.items[2]).toEqual(backend[2]);
    await expectBackend("different", { items: backend }, rows("a2"));
  });

  it("draws a page shown to the person from the journal with the backend's row, and falls back on another page or version", async () => {
    const attachments = [{ id: "a".repeat(32), name: "Rapor.html", kind: "text", mime: "text/html", size: 2048 }];
    const input = { artifact_id: "art_0123456789abcdef", publish_id: "uar_1", version: 2, title: "Rapor", at: "2026-12-10T10:00:00Z", _amadeusTurn: { id: "t1", seq: 3 } };
    const backend = [...history, wire("turn:t1:3", "user_artifact", null, { input, attachments: attachments as never })];
    const rows = (fields: object = {}) => journalPage([...matchingRows(), itemRow("turn:t1:3", 1, { type: "fast_warning", status: "completed",
      text: "Artifact hazır: Rapor (sürüm 2)", title: "Rapor", artifact_id: "art_0123456789abcdef", version: 2, publish_id: "uar_1",
      attachment_id: "a".repeat(32), size: 2048, at: "2026-12-10T10:00:00Z", ...fields })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows()).args);
    expect(decision).toMatchObject({ source: "journal" });
    expect(decision.items[2]).toEqual(backend[2]);
    await expectBackend("different", { items: backend }, rows({ attachment_id: "b".repeat(32) }));
  });

  it("draws a room_update with its kind and input from the backend", async () => {
    const backend = [wire("r1", "room_update", "oda", { input: { room: "x" } })];
    const rows = journalPage([epochRow(), userRow("r1", "oda")]);
    const decision = await decideHistorySource(setup({ items: backend }, rows).args);
    expect(decision).toMatchObject({ source: "journal" });
    expect(decision.items[0]).toMatchObject({ id: "r1", kind: "room_update", input: { room: "x" } });
  });

  it("matches user attachment id lists and draws the backend attachments; a difference falls back", async () => {
    const attachments = [{ id: "f1", name: "a.png", kind: "image", mime: "image/png", size: 9 }, { id: "f2", name: "b.png", kind: "image", mime: "image/png", size: 8 }];
    const backend = [wire("u1", "user", "merhaba", { attachments: attachments as never })];
    const rows = (ids: string[]) => journalPage([epochRow(), row("user_message", { client_message_id: "u1", turn_id: "t1", data: { text: "merhaba", attachment_ids: ids } })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows(["f1", "f2"])).args);
    expect(decision).toMatchObject({ source: "journal" });
    expect(decision.items[0].attachments).toEqual(attachments);
    await expectBackend("different", { items: backend }, rows(["f2", "f1"]));
    await expectBackend("different", { items: backend }, rows(["f1"]));
    await expectBackend("different", { items: backend }, rows([]));
  });

  it("reads an imported mid-turn row inside its turn; a row that lost the mark falls back to the backend", async () => {
    const backend = [wire("m1", "user", "ilk iş"), wire("turn:t1:2", "text", "önce"), wire("q1", "user", "ek", { input: { mid_turn: true } }),
      wire("turn:t1:4", "text", "sonra"), wire("m2", "user", "ikinci iş")];
    // The shape the gateway's import writes (legacy ids, fence 0): the mid-turn row has no client_message_id.
    const rows = (midTurn: Record<string, unknown>) => journalPage([epochRow("legacy_import"),
      row("user_message", { fence: 0, item_id: "legacy:m1", client_message_id: "m1", data: { text: "ilk iş" } }),
      row("item", { fence: 0, item_id: "legacy:turn:t1:2", turn_id: "t1", revision: 1, data: { type: "text", status: "completed", text: "önce" } }),
      row("user_message", { fence: 0, item_id: "legacy:q1", ...midTurn }),
      row("item", { fence: 0, item_id: "legacy:turn:t1:4", turn_id: "t1", revision: 1, data: { type: "text", status: "completed", text: "sonra" } }),
      row("user_message", { fence: 0, item_id: "legacy:m2", client_message_id: "m2", data: { text: "ikinci iş" } })]);
    const decision = await decideHistorySource(setup({ items: backend }, rows({ turn_id: "t1", data: { text: "ek", mid_turn: true, input_id: "q1" } })).args);
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => [item.id, isMidTurnUser(item)])).toEqual([
      ["m1", false], ["turn:t1:2", false], ["q1", true], ["turn:t1:4", false], ["m2", false]]);
    // Imported by a build that dropped the mark: q1 would open a turn of its own.
    await expectBackend("different", { items: backend }, rows({ client_message_id: "q1", data: { text: "ek" } }));
  });

  it("draws from the journal when it holds waiting_account and approval rows the backend never stores", async () => {
    const rows = journalPage([...matchingRows(),
      itemRow("turn:t1:w1", 1, { type: "waiting_account", status: "pending" }), itemRow("turn:t1:w2", 1, { type: "waiting_account", status: "pending" }),
      itemRow("turn:t1:a1", 1, { type: "approval", status: "pending" }), itemRow("turn:t1:a2", 1, { type: "approval", status: "decided" }),
      itemRow("turn:t1:a3", 1, { type: "approval", status: "stale" })]);
    const decision = await decideHistorySource(setup({}, rows).args);
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => item.kind)).toEqual(["user", "text"]);
  });

  it("falls back on a truncated tool output", async () => {
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "tool", null, { tool: "Bash", output: "x", is_error: false })];
    const rows = journalPage([epochRow(), userRow("u1", "merhaba"),
      itemRow("turn:t1:2", 1, { type: "tool_call", status: "completed", tool: "Bash", output: "x", truncated: true })]);
    await expectBackend("unproven", { items: backend }, rows);
  });

  it("ignores the session row every Claude/Codex turn starts with: it has no backend counterpart", async () => {
    const rows = journalPage([...matchingRows(), itemRow("turn:t1:9", 1, { type: "session", cli_session_id: "cli-1" })]);
    const decision = await decideHistorySource(setup({}, rows).args);
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => item.kind)).toEqual(history.map((item) => item.kind));
  });

  it("draws a legacy-import style done item (an item row) when cost and tokens match, and falls back when they differ", async () => {
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam"), wire("turn:t1:5", "done", null, { cost_usd: 0.1, input_tokens: 1, output_tokens: 2 })];
    const rows = (cost: number) => journalPage([...matchingRows(), itemRow("turn:t1:5", 1, { type: "done", cost_usd: cost, input_tokens: 1, output_tokens: 2 })]);
    expect((await decideHistorySource(setup({ items: backend }, rows(0.1)).args)).source).toBe("journal");
    await expectBackend("different", { items: backend }, rows(0.2));
  });

  it("keeps the backend's done input when drawing from the journal, so no stored row changes", async () => {
    const stored = { context_tokens: 31000, context_window: 200000, _amadeusTurn: { id: "t1", seq: 5, settled: true } };
    const backend = [...history, wire("turn:t1:5", "done", null, { cost_usd: 0.1, input_tokens: 1, output_tokens: 2, input: stored })];
    const legacy = [...history, wire("turn:t1:5", "done", null, { cost_usd: 0.1, input_tokens: 1, output_tokens: 2 })];
    const rows = journalPage([...matchingRows(),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: 0.1, input_tokens: 1, output_tokens: 2, context_tokens: 9, context_window: 10 } })]);
    const drawn = await decideHistorySource(setup({ items: backend }, rows).args);
    expect(drawn.source).toBe("journal");
    expect(drawn.items[2].input).toEqual(stored);
    // A done saved before the numbers were stored stays as stored, too.
    const old = await decideHistorySource(setup({ items: legacy }, rows).args);
    expect(old.source).toBe("journal");
    expect(old.items[2].input).toBeNull();
  });

  it("does not draw a journal holding a compact row yet: the backend copy is drawn", async () => {
    const backend = [...history, wire("turn:t1:3", "compact", null, { input: { compact_trigger: "manual" } })];
    await expectBackend("unproven", { items: backend },
      journalPage([...matchingRows(), itemRow("turn:t1:3", 1, { type: "compact", status: "completed", compact_trigger: "manual" })]));
  });

  it("falls back when the content differs: same length other text, other kind, other cost", async () => {
    await expectBackend("different", {}, journalPage([epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "text", text: "selaz" })]));
    await expectBackend("different", {}, journalPage([epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "thinking", text: "selam" })]));
    const withDone = [...history, wire("turn:t1:5", "done", null, { cost_usd: 0.1, input_tokens: 1, output_tokens: 2 })];
    const doneRow = (cost: number) => journalPage([...matchingRows(),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: cost, input_tokens: 1, output_tokens: 2 } })]);
    await expectBackend("different", { items: withDone }, doneRow(0.2));
    expect((await decideHistorySource(setup({ items: withDone }, doneRow(0.1)).args)).source).toBe("journal");
  });

  it("draws from the journal on an exact match, with the backend ids, stopped turns included", async () => {
    const backend = [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam"), wire("turn:t1:8", "done", null, { cost_usd: 0.1 }),
      wire("u2", "user", "dur"), wire("rand-1", "stopped", "Durduruldu")];
    const rows = [epochRow(), userRow("u1", "merhaba"), itemRow("turn:t1:2", 1, { type: "text", text: "selam" }),
      row("terminal", { turn_id: "t1", data: { reason: "done", cost_usd: 0.1 } }),
      row("user_message", { client_message_id: "u2", turn_id: "t2", data: { text: "dur" } }),
      row("terminal", { turn_id: "t2", data: { reason: "stopped" } })];
    const { args, logs } = setup({ items: backend }, journalPage(rows));
    const decision = await decideHistorySource(args);
    expect(decision).toMatchObject({ source: "journal", reason: "journal" });
    expect(decision.items.map((item) => item.id)).toEqual(backend.map((item) => item.id));
    expect(decision.items.map((item) => item.kind)).toEqual(backend.map((item) => item.kind));
    expect(logs).toEqual(["Defter okuması: journal (backend 5, defter 5)."]);
    expect(logs.join("")).not.toContain("merhaba");
  });
});

// (VPS-2b fix2 3) The epoch the shadow read and the history decision take is picked as before the loop-based maximum:
// `epochs.length > 0 ? Math.max(...epochs) : null`, a null epoch taking every row. Bound here case by case.
describe("epoch selection (unchanged)", () => {
  const noEpoch = <T extends { epoch?: unknown }>(value: T) => { const { epoch: _e, ...rest } = value; return rest; };
  // The selection the shadow path made before maxOf, kept here as the reference.
  const oldSelection = (rows: Record<string, unknown>[]) => {
    const valid = rows.filter((entry) => typeof entry.seq === "number");
    const epochs = valid.map((entry) => entry.epoch).filter((epoch): epoch is number => typeof epoch === "number" && Number.isFinite(epoch));
    const current = epochs.length > 0 ? Math.max(...epochs) : null;
    return valid.filter((entry) => current === null || entry.epoch === current);
  };
  const cases: [string, () => Record<string, unknown>[], string[]][] = [
    ["no row with an epoch", () => [noEpoch(userRow("u1", "a")), noEpoch(itemRow("turn:t1:2", 1, { type: "text", text: "b" }))], ["a", "b"]],
    ["one epoch", () => [epochRow(), userRow("u1", "a"), itemRow("turn:t1:2", 1, { type: "text", text: "b" })], ["a", "b"]],
    ["several epochs: the newest only", () => [userRow("u0", "eski", 1), epochRow("reset", 3), userRow("u1", "a", 3),
      itemRow("turn:t1:2", 1, { type: "text", text: "b" }, 2)], ["a"]],
    ["mixed: rows without an epoch next to one that has it", () => [noEpoch(userRow("u0", "epochsuz")), userRow("u1", "a", 2),
      noEpoch(itemRow("turn:t1:9", 1, { type: "text", text: "x" }))], ["a"]],
  ];
  for (const [name, make, texts] of cases) {
    it(`${name}: the same items as the old selection`, () => {
      const rows = make();
      expect(projectJournalRows(rows)).toEqual(projectJournalRows(oldSelection(rows)));
      expect(projectJournalRows(rows).map((entry) => entry.text)).toEqual(texts);
    });
  }

  const meta: GatewayMeta = { apiVersion: 1, minClientApi: 1, capabilities: ["chat.stream", "chat.journal"], gatewayVersion: "x" };
  const decide = (rows: object[]) => decideHistorySource({ sessionId: 12, meta, isTurnActive: () => false, enabled: true,
    items: [wire("u1", "user", "merhaba"), wire("turn:t1:2", "text", "selam")], log: () => {},
    send: async () => ({ ok: true, epoch: 1, rows, has_more: false }) });
  it("the history decision's unproven check takes the same rows", async () => {
    const matching = (epoch?: number) => [userRow("u1", "merhaba", epoch ?? 1), itemRow("turn:t1:2", 1, { type: "text", text: "selam" }, epoch ?? 1)];
    // No epoch anywhere: every row is looked at, so a future type among them is unproven (as before).
    expect((await decide([...matching().map(noEpoch), noEpoch(itemRow("turn:t1:3", 1, { type: "gelecek_tur" }))])).reason).toBe("unproven");
    expect((await decide(matching().map(noEpoch))).reason).toBe("journal");
    // One epoch, and several: a future type in an older epoch (or without one) is not looked at.
    expect((await decide([...matching(1), itemRow("turn:t1:3", 1, { type: "gelecek_tur" }, 1)])).reason).toBe("unproven");
    expect((await decide([itemRow("turn:t1:3", 1, { type: "gelecek_tur" }, 1), ...matching(2)])).reason).toBe("journal");
    expect((await decide([noEpoch(itemRow("turn:t1:3", 1, { type: "gelecek_tur" })), ...matching(2)])).reason).toBe("journal");
  });
});
