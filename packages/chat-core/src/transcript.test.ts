import assert from "node:assert/strict";
import test from "node:test";
import { accountlessNoticeText, automationSourceLine, emptyTranscript, forkAnchorOf, fromWire, isMidTurnUser, parseContextBreakdown, planModeOfEvent, toWire, transcriptReducer, type StreamEvent, type TranscriptState } from "./transcript.ts";

const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

test("a compact event becomes a compact item that closes the open text", () => {
  let state = event(emptyTranscript, "t1", { type: "text", delta: "before" });
  state = event(state, "c1", { type: "compact", compact_trigger: "auto", pre_tokens: 152000, post_tokens: 31000 });
  state = event(state, "t2", { type: "text", delta: "after" });
  assert.deepEqual(state.items.map((item) => item.kind), ["text", "compact", "text"]);
  assert.deepEqual(state.items[1], { id: "c1", kind: "compact", compactTrigger: "auto", preTokens: 152000, postTokens: 31000 });
  assert.equal(state.items[0].text, "before");
});

test("a compact event keeps only the fields the gateway reported", () => {
  const bare = event(emptyTranscript, "c1", { type: "compact" }).items[0];
  assert.deepEqual(bare, { id: "c1", kind: "compact" });
  const odd = event(emptyTranscript, "c2", { type: "compact", compact_trigger: "later", pre_tokens: -1, post_tokens: 1.5 }).items[0];
  assert.deepEqual(odd, { id: "c2", kind: "compact" });
  // No text: a client that does not know the kind (mobile) draws nothing for it.
  assert.equal(bare.text, undefined);
});

test("done context and compact numbers survive the wire round trip", () => {
  let state = event(emptyTranscript, "c1", { type: "compact", compact_trigger: "manual", pre_tokens: 152000, post_tokens: 31000 });
  state = event(state, "d1", { type: "done", cost_usd: 0.1, input_tokens: 5, output_tokens: 6, context_tokens: 31000, context_window: 200000 });
  const wire = toWire(state.items);
  assert.deepEqual(wire[0].input, { compact_trigger: "manual", pre_tokens: 152000, post_tokens: 31000 });
  assert.deepEqual(wire[1].input, { context_tokens: 31000, context_window: 200000 });
  const back = fromWire(JSON.parse(JSON.stringify(wire)));
  assert.equal(back[0].kind, "compact");
  assert.equal(back[0].compactTrigger, "manual");
  assert.equal(back[0].preTokens, 152000);
  assert.equal(back[0].postTokens, 31000);
  assert.equal(back[1].contextTokens, 31000);
  assert.equal(back[1].contextWindow, 200000);
});

test("a compaction model's name and fallback reason survive the wire round trip (H3.2a)", () => {
  let state = event(emptyTranscript, "c1", { type: "compact", compact_trigger: "auto", compact_model: "qwen3:8b" });
  state = event(state, "c2", { type: "compact", compact_trigger: "manual", compact_fallback: "yan iş modeli boş özet döndürdü" });
  state = event(state, "c3", { type: "compact", compact_model: "  ", compact_fallback: 7 as unknown as string });
  assert.deepEqual(state.items[0], { id: "c1", kind: "compact", compactTrigger: "auto", compactModel: "qwen3:8b" });
  assert.deepEqual(state.items[1], { id: "c2", kind: "compact", compactTrigger: "manual", compactFallback: "yan iş modeli boş özet döndürdü" });
  assert.deepEqual(state.items[2], { id: "c3", kind: "compact" });
  const wire = toWire(state.items);
  assert.deepEqual(wire[0].input, { compact_trigger: "auto", compact_model: "qwen3:8b" });
  const back = fromWire(JSON.parse(JSON.stringify(wire)));
  assert.equal(back[0].compactModel, "qwen3:8b");
  assert.equal(back[1].compactFallback, "yan iş modeli boş özet döndürdü");
  assert.equal(back[2].compactModel, undefined);
});

test("done context merges with whatever the done input already holds", () => {
  const done = { id: "d1", kind: "done" as const, input: { _amadeusTurn: { id: "T", seq: 3, settled: true } },
    contextTokens: 10, contextWindow: 100 };
  const [wire] = toWire([done]);
  assert.deepEqual(wire.input, { _amadeusTurn: { id: "T", seq: 3, settled: true }, context_tokens: 10, context_window: 100 });
  // Saving the reloaded item again does not change it.
  assert.deepEqual(toWire(fromWire([wire]))[0].input, wire.input);
});

test("a done without context keeps its old wire shape", () => {
  const state = event(emptyTranscript, "d1", { type: "done", cost_usd: 0.1, input_tokens: 5, output_tokens: 6 });
  assert.equal(toWire(state.items)[0].input, null);
  const [back] = fromWire(toWire(state.items));
  assert.equal(back.contextTokens, undefined);
  assert.equal(back.contextWindow, undefined);
});

test("broken stored numbers are not restored", () => {
  const base = { text: null, tool: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
  const [half, wrong, zero] = fromWire([
    { ...base, id: "d1", kind: "done", input: { context_tokens: 10 } },
    { ...base, id: "d2", kind: "done", input: { context_tokens: "10", context_window: 100 } },
    { ...base, id: "d3", kind: "done", input: { context_tokens: 0, context_window: 0 } },
  ]);
  assert.equal(half.contextTokens, undefined);
  assert.equal(wrong.contextTokens, undefined);
  assert.equal(zero.contextWindow, undefined);
  assert.equal(toWire([{ id: "d4", kind: "done", contextTokens: 5, contextWindow: 0 }])[0].input, null);
  // Context keys on a non-done item are ignored.
  const [text] = fromWire([{ ...base, id: "t1", kind: "text", text: "x", input: { context_tokens: 1, context_window: 2 } }]);
  assert.equal(text.contextTokens, undefined);
});

const claudeBreakdown = {
  source: "claude",
  categories: [
    { id: "system_prompt", kind: "used", tokens: 3175 },
    { id: "system_tools_deferred", kind: "deferred", tokens: 9000 },
    { id: "messages", kind: "used", tokens: 12000 },
    { id: "free_space", kind: "free", tokens: 150000 },
  ],
  mcp_servers: [{ server: "amadeus", tokens: 1200 }],
  memory_files: [{ name: "CLAUDE.md", tokens: 800 }],
  messages: { tool_call_tokens: 100, tool_result_tokens: 200, attachment_tokens: 0, assistant_tokens: 300, user_tokens: 400, other_tokens: 0 },
  autocompact_threshold: 167000,
};

test("a compacting event leaves the transcript as it is, open text included", () => {
  const before = event(emptyTranscript, "t1", { type: "text", delta: "a" });
  const after = event(before, "x", { type: "compacting" });
  assert.equal(after, before);
});

test("done.context_breakdown becomes contextBreakdown and survives the wire round trip", () => {
  const state = event(emptyTranscript, "d1", { type: "done", context_tokens: 25000, context_window: 200000, context_breakdown: claudeBreakdown });
  const done = state.items[0];
  assert.deepEqual(done.contextBreakdown?.categories.map((c) => c.id), ["system_prompt", "system_tools_deferred", "messages", "free_space"]);
  assert.deepEqual(done.contextBreakdown?.mcpServers, [{ server: "amadeus", tokens: 1200 }]);
  assert.equal(done.contextBreakdown?.messages?.toolResultTokens, 200);
  assert.equal(done.contextBreakdown?.autocompactThreshold, 167000);
  const wire = toWire(state.items)[0];
  assert.deepEqual(wire.input, { context_tokens: 25000, context_window: 200000, context_breakdown: claudeBreakdown });
  const [back] = fromWire(JSON.parse(JSON.stringify([wire])));
  assert.deepEqual(back.contextBreakdown, done.contextBreakdown);
  assert.equal(back.contextTokens, 25000);
});

test("a breakdown keeps unknown ids and kinds and drops broken entries", () => {
  const parsed = parseContextBreakdown({
    source: "codex",
    categories: [
      { id: "cached_input", kind: "used", tokens: 4000 },
      { id: "future_thing", kind: "mystery", tokens: 10 },
      { id: "negative", kind: "used", tokens: -1 },
      { id: "fraction", kind: "used", tokens: 1.5 },
      { id: "", kind: "used", tokens: 1 },
      { kind: "used", tokens: 1 },
      "junk",
    ],
    mcp_servers: [{ server: "x", tokens: "1" }],
    memory_files: null,
    messages: { user_tokens: -5, assistant_tokens: 3 },
    autocompact_threshold: -1,
  });
  assert.deepEqual(parsed, {
    source: "codex",
    categories: [{ id: "cached_input", kind: "used", tokens: 4000 }, { id: "future_thing", kind: "mystery", tokens: 10 }],
    mcpServers: [], memoryFiles: [], messages: { assistantTokens: 3 },
  });
  for (const raw of [undefined, null, "x", [], {}, { categories: [{ id: "a", kind: "used", tokens: -1 }] }]) {
    assert.equal(parseContextBreakdown(raw), undefined);
  }
});

test("a broken stored breakdown is ignored and the context numbers still load", () => {
  const base = { text: null, tool: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
  const [done] = fromWire([{ ...base, id: "d1", kind: "done", input: { context_tokens: 10, context_window: 100, context_breakdown: "bad" } }]);
  assert.equal(done.contextTokens, 10);
  assert.equal(done.contextBreakdown, undefined);
  // A done without a breakdown keeps its old wire shape.
  assert.deepEqual(toWire([{ id: "d2", kind: "done", contextTokens: 10, contextWindow: 100 }])[0].input, { context_tokens: 10, context_window: 100 });
});

test("a done's fork anchor goes into the transcript and survives the wire round trip", () => {
  let state = event(emptyTranscript, "t1", { type: "text", delta: "ok" });
  state = event(state, "d1", { type: "done", input_tokens: 1, output_tokens: 1, context_tokens: 10, context_window: 100,
    fork_anchor: "5bfea14d-30ad-47b4-a7c9-d2cd87b285cd" });
  assert.equal(state.items[1].forkAnchor, "5bfea14d-30ad-47b4-a7c9-d2cd87b285cd");
  const wire = toWire(state.items);
  assert.deepEqual(wire[1].input, { context_tokens: 10, context_window: 100, fork_anchor: "5bfea14d-30ad-47b4-a7c9-d2cd87b285cd" });
  const back = fromWire(JSON.parse(JSON.stringify(wire)));
  assert.equal(back[1].forkAnchor, "5bfea14d-30ad-47b4-a7c9-d2cd87b285cd");
  assert.deepEqual(toWire(back)[1].input, wire[1].input);
});

test("records saved without a fork anchor load as before", () => {
  const base = { text: null, tool: null, output: null, is_error: null, cost_usd: 0.1, input_tokens: 1, output_tokens: 1 };
  const [plain, other, odd] = fromWire([
    { ...base, id: "d1", kind: "done", input: null },
    { ...base, id: "d2", kind: "done", input: { context_tokens: 10, context_window: 100 } },
    { ...base, id: "d3", kind: "done", input: { fork_anchor: 42 } },
  ]);
  assert.equal(plain.forkAnchor, undefined);
  assert.equal(other.forkAnchor, undefined);
  assert.equal(other.contextTokens, 10);
  assert.equal(odd.forkAnchor, undefined);
  assert.equal(toWire([plain])[0].input, null);
  // A done event without the field (Codex, Ollama, older gateways) adds nothing.
  assert.equal(event(emptyTranscript, "d", { type: "done" }).items[0].forkAnchor, undefined);
});

test("forkAnchorOf takes the anchor of the done that ends the items", () => {
  const done = (id: string, forkAnchor?: string) => ({ id, kind: "done" as const, ...(forkAnchor ? { forkAnchor } : {}) });
  const user = { id: "u", kind: "user" as const, text: "x" };
  assert.equal(forkAnchorOf([user, done("d1", "a-1")]), "a-1");
  assert.equal(forkAnchorOf([user, done("d1", "a-1"), { id: "w", kind: "fast_warning" as const, text: "w" }]), "a-1");
  assert.equal(forkAnchorOf([user, done("d1")]), undefined);
  assert.equal(forkAnchorOf([user, done("d1", "a-1"), { id: "e", kind: "error" as const, text: "x" }]), undefined);
  assert.equal(forkAnchorOf([user, done("d1", "a-1"), { id: "s", kind: "stopped" as const, text: "x" }]), undefined);
  assert.equal(forkAnchorOf([done("d0", "a-0"), user, { id: "t", kind: "text" as const, text: "half" }]), undefined);
  assert.equal(forkAnchorOf([]), undefined);
});

test("a user_message event becomes a mid-turn user item keyed by its input id, once", () => {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "ilk" });
  state = event(state, "turn:t1:1", { type: "text", delta: "önce" });
  state = event(state, "turn:t1:2", { type: "user_message", delta: "ek", input_id: "q1" });
  state = event(state, "turn:t1:3", { type: "text", delta: "sonra" });
  // A replay or recovery delivers the same event again under its stream id.
  state = event(state, "turn:t1:2", { type: "user_message", delta: "ek", input_id: "q1" });
  assert.deepEqual(state.items.map((item) => [item.id, item.kind, item.text]), [
    ["m1", "user", "ilk"], ["turn:t1:1", "text", "önce"], ["q1", "user", "ek"], ["turn:t1:3", "text", "sonra"],
  ]);
  assert.equal(isMidTurnUser(state.items[2]), true);
  assert.equal(isMidTurnUser(state.items[0]), false);
  // The mark survives the wire round trip (it lives in input, no schema change).
  const back = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  assert.equal(isMidTurnUser(back[2]), true);
  assert.equal(isMidTurnUser(back[0]), false);
});

test("a user_message without an input id falls back to its stream id", () => {
  const state = event(emptyTranscript, "turn:t1:4", { type: "user_message", delta: "ek" });
  assert.equal(state.items[0].id, "turn:t1:4");
  assert.equal(state.items[0].kind, "user");
});

// H3.1f-2: provider_retry (native turns only) takes back what the failed request streamed.
const user = (state: TranscriptState, id: string, text: string) => transcriptReducer(state, { type: "user", id, text });

test("provider_retry drops the failed attempt's text and thinking, and the retry streams afresh", () => {
  let state = user(emptyTranscript, "u1", "say it");
  state = event(state, "e1", { type: "thinking", delta: "plan" });
  state = event(state, "e2", { type: "text", delta: "1, 2" });
  state = event(state, "e3", { type: "provider_retry" });
  assert.deepEqual(state.items.map((item) => item.id), ["u1"]);
  state = event(state, "e4", { type: "text", delta: "1, 2, 3" });
  state = event(state, "e5", { type: "done" });
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`), ["user:say it", "text:1, 2, 3", "done:"]);
});

test("provider_retry keeps what came before the failed request", () => {
  let state = user(emptyTranscript, "u1", "write it");
  state = event(state, "e1", { type: "text", delta: "I will write" });
  state = event(state, "e2", { type: "tool_use", tool: "Write", call_id: "c1", input: { path: "a.txt", content: "x" } });
  state = event(state, "e3", { type: "tool_result", tool: "Write", call_id: "c1", output: "ok" });
  state = event(state, "e4", { type: "text", delta: "Done wri" });
  state = event(state, "e5", { type: "provider_retry" });
  state = event(state, "e6", { type: "text", delta: "Done." });
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? item.tool ?? ""}`),
    ["user:write it", "text:I will write", "tool:Write", "text:Done."]);
  // A retry before anything streamed changes nothing.
  const same = event(state, "e7", { type: "done" });
  assert.equal(event(same, "e8", { type: "provider_retry" }), same);
});

test("the native turn limit reads as one failed turn: its error, then done", () => {
  let state = user(emptyTranscript, "u1", "go");
  state = event(state, "e1", { type: "tool_use", tool: "Bash", call_id: "c1", input: { command: "ls" } });
  state = event(state, "e2", { type: "tool_result", tool: "Bash", call_id: "c1", output: "a" });
  state = event(state, "e3", { type: "error", message: "tur sınırına ulaşıldı (40) - görev tamamlanmadı" });
  state = event(state, "e4", { type: "done", input_tokens: 10, output_tokens: 2 });
  assert.deepEqual(state.items.map((item) => item.kind), ["user", "tool", "error", "done"]);
  assert.equal(state.items.filter((item) => item.kind === "error").length, 1);
});

// H3.2d: a bridged turn moved to another account before any content; only startup session events came before.
test("a bridged account_switch between two session events leaves one notice and the answer", () => {
  let state = user(emptyTranscript, "u1", "merhaba");
  state = event(state, "e1", { type: "session", cli_session_id: "cli-first" });
  state = event(state, "e2", { type: "account_switch", message: "Hesap değişti: a → b (hız sınırı)",
    from_account: "a", to_account: "b", error_class: "rate_limited" });
  state = event(state, "e3", { type: "session", cli_session_id: "cli-second" });
  state = event(state, "e4", { type: "text", delta: "tamam" });
  state = event(state, "e5", { type: "done", cli_session_id: "cli-second" });
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`),
    ["user:merhaba", "fast_warning:Hesap değişti: a → b (hız sınırı)", "text:tamam", "done:"]);
});

// H3.6h: the gateway's own notice line (a native turn going on without an external connector).
test("a notice event is one notice line, kept with the chat; an empty one adds nothing", () => {
  let state = user(emptyTranscript, "u1", "dosyaları listele");
  state = event(state, "e1", { type: "session", cli_session_id: "s" });
  state = event(state, "e2", { type: "notice", message: "Bağlayıcı uyarısı - GitHub: açılamadı (zaman aşımı)" });
  state = event(state, "e3", { type: "notice", message: "  " });
  state = event(state, "e4", { type: "text", delta: "tamam" });
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`),
    ["user:dosyaları listele", "fast_warning:Bağlayıcı uyarısı - GitHub: açılamadı (zaman aşımı)", "text:tamam"]);
  assert.equal(fromWire(toWire(state.items))[1]?.text, "Bağlayıcı uyarısı - GitHub: açılamadı (zaman aşımı)");
});

// H3.2c: a native main chat's request moved to another account.
test("account_switch takes back the failed request and leaves one notice line", () => {
  let state = user(emptyTranscript, "u1", "devam et");
  state = event(state, "e1", { type: "text", delta: "yarım ya" });
  state = event(state, "e2", { type: "provider_retry", message: "Hesap değişti: a → b (kota doldu)" });
  state = event(state, "e3", { type: "account_switch", message: "Hesap değişti: a → b (kota doldu)",
    from_account: "a", to_account: "b", error_class: "quota_exhausted" });
  state = event(state, "e4", { type: "text", delta: "tam yanıt" });
  state = event(state, "e5", { type: "done", account: "b" });
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`),
    ["user:devam et", "fast_warning:Hesap değişti: a → b (kota doldu)", "text:tam yanıt", "done:"]);
  // Without its own line the notice is made from the fields.
  const bare = event(emptyTranscript, "x", { type: "account_switch", from_account: "a", to_account: "b", error_class: "auth" });
  assert.equal(bare.items[0]?.text, "Hesap değişti: a → b (kimlik reddedildi)");
  // The notice is stored with the chat and comes back the same.
  assert.equal(fromWire(toWire(state.items))[1]?.text, "Hesap değişti: a → b (kota doldu)");
  // L1: the accounts and the reason are kept on the item (a client draws its own line with labels) and stored.
  assert.deepEqual(state.items[1], { id: "e3", kind: "fast_warning", text: "Hesap değişti: a → b (kota doldu)",
    fromAccount: "a", toAccount: "b", errorClass: "quota_exhausted" });
  const back = fromWire(toWire(state.items))[1];
  assert.equal(back?.fromAccount, "a");
  assert.equal(back?.toAccount, "b");
  assert.equal(back?.errorClass, "quota_exhausted");
  // An older stored notice without them is just its line.
  const old = fromWire([{ id: "n", kind: "fast_warning", text: "Hesap değişti: a → b", tool: null, input: null, output: null,
    is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }])[0];
  assert.equal(old?.fromAccount, undefined);
  assert.equal(old?.text, "Hesap değişti: a → b");
});

// L1 fix 2: without the account fields the gateway's line (which names ids) is not kept.
test("a notice without account fields loses the ids its account switch line carries", () => {
  assert.equal(accountlessNoticeText("Hesap değişti: a@example.com → b@example.com (kota doldu)"), "Hesap değişti (kota doldu)");
  assert.equal(accountlessNoticeText("Hesap değişti: a@example.com → b@example.com"), "Hesap değişti");
  assert.equal(accountlessNoticeText("Hesap değişti: a → b (b@example.com)"), "Hesap değişti");
  assert.equal(accountlessNoticeText("Hesap değişti (kota doldu)"), "Hesap değişti (kota doldu)");
  assert.equal(accountlessNoticeText("Hızlı mod kapalı (kota doldu)"), "Hızlı mod kapalı (kota doldu)");
  const old = event(emptyTranscript, "e1", { type: "account_switch", message: "Hesap değişti: a → b (hız sınırı)" });
  assert.equal(old.items[0]?.text, "Hesap değişti (hız sınırı)");
  const bare = event(emptyTranscript, "e2", { type: "account_switch", error_class: "auth" });
  assert.equal(bare.items[0]?.text, "Hesap değişti (kimlik reddedildi)");
});

test("a notice that only starts like an account switch line is left as it is", () => {
  for (const text of ["Hesap değişti: bu oturumda hızlı mod kapalı", "Hesap değişti: bu oturumda hızlı mod kapalı (kota doldu)",
    "Hesap değişti: a → ", "Hesap değişti: a →  (kota doldu)", "Hesap değişti:  → b"]) {
    assert.equal(accountlessNoticeText(text), text);
  }
  const text = "Hesap değişti: bu oturumda hızlı mod kapalı";
  const live = event(emptyTranscript, "e1", { type: "account_switch", message: text });
  assert.equal(live.items[0]?.text, text);
});

test("a terminal error no account could serve keeps its structured fields; a plain error stays as it was", () => {
  const exhausted = event(emptyTranscript, "e1", { type: "error", message: "HTTP 402", error_class: "payment_required",
    account: "b", retry_at: "2026-11-29T12:00:00Z" });
  assert.deepEqual(exhausted.items[0], { id: "e1", kind: "error", text: "HTTP 402", errorClass: "payment_required",
    account: "b", retryAt: "2026-11-29T12:00:00Z" });
  const unknownTime = event(emptyTranscript, "e1", { type: "error", message: "x", error_class: "auth", retry_at: "0001-01-01T00:00:00Z" });
  assert.equal(unknownTime.items[0]?.retryAt, undefined);
  const plain = event(emptyTranscript, "e1", { type: "error", message: "bağlantı kesildi", retry_at: "0001-01-01T00:00:00Z" });
  assert.deepEqual(plain.items[0], { id: "e1", kind: "error", text: "bağlantı kesildi" });
  // L1: the fields are stored with the message (in its input) and come back the same; a plain error stores nothing new.
  assert.deepEqual(toWire(exhausted.items)[0]?.input, { error_class: "payment_required", account: "b", retry_at: "2026-11-29T12:00:00Z" });
  const back = fromWire(JSON.parse(JSON.stringify(toWire(exhausted.items))))[0];
  assert.deepEqual([back?.errorClass, back?.account, back?.retryAt], ["payment_required", "b", "2026-11-29T12:00:00Z"]);
  assert.equal(toWire(plain.items)[0]?.input, null);
});

// H5.1f: the model put the chat in plan mode (native EnterPlanMode). One notice line, kept with the chat.
test("a plan_mode event is one notice line, with the model's reason when it gave one", () => {
  let state = user(emptyTranscript, "u1", "bunu yeniden düzenle");
  state = event(state, "e1", { type: "plan_mode", plan_mode: true, plan_source: "model", message: "çok dosyalı değişiklik", session_id: "chat-1" });
  state = event(state, "e2", { type: "plan_mode", plan_mode: true, plan_source: "model", message: "  " });
  state = event(state, "e3", { type: "plan_mode", plan_mode: true, unknown_field: 1 } as StreamEvent);
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`), [
    "user:bunu yeniden düzenle",
    "fast_warning:Plan moduna geçildi: çok dosyalı değişiklik",
    "fast_warning:Plan moduna geçildi",
    "fast_warning:Plan moduna geçildi",
  ]);
  assert.equal(fromWire(toWire(state.items))[1]?.text, "Plan moduna geçildi: çok dosyalı değişiklik");
});

test("a plan_mode event that does not enter plan mode adds nothing", () => {
  const state = user(emptyTranscript, "u1", "merhaba");
  assert.equal(event(state, "e1", { type: "plan_mode", plan_mode: false }), state);
  assert.equal(event(state, "e2", { type: "plan_mode" }), state);
});

// H7.1c: a goal change (the goal tools, the person's endpoints, the goal loop) is one notice line with the gateway's
// own text, the same line the journal keeps; the goal itself is the goal card's, not the transcript's.
test("a goal event is one notice line with its message, and nothing without one", () => {
  let state = user(emptyTranscript, "u1", "testleri bitir");
  state = event(state, "g1", { type: "goal", goal_change: "created", message: "Hedef başladı: Tüm testleri geçir",
    goal: { id: "goal_1", status: "active" }, session_id: "chat-1" });
  const before = state;
  state = event(state, "g2", { type: "goal", goal_change: "cleared", goal: null, message: "  " });
  assert.equal(state, before);
  state = event(state, "g3", { type: "goal", goal_change: "someday", message: "Hedef sınırı: 30 tur" } as StreamEvent);
  assert.deepEqual(state.items.map((item) => `${item.kind}:${item.text ?? ""}`), [
    "user:testleri bitir",
    "fast_warning:Hedef başladı: Tüm testleri geçir",
    "fast_warning:Hedef sınırı: 30 tur",
  ]);
  assert.equal(fromWire(toWire(state.items))[1]?.text, "Hedef başladı: Tüm testleri geçir");
});

test("planModeOfEvent reads the chat's plan state from a plan_mode event only", () => {
  assert.equal(planModeOfEvent({ type: "plan_mode", plan_mode: true }), true);
  assert.equal(planModeOfEvent({ type: "plan_mode", plan_mode: false }), false);
  assert.equal(planModeOfEvent({ type: "plan_mode" }), undefined);
  assert.equal(planModeOfEvent({ type: "text", plan_mode: true }), undefined);
});

// H7.3a: the model's notice to the person (NotifyUser).
test("a user_notice event is a user_notice item between the text before and after it", () => {
  let state = event(emptyTranscript, "t1", { type: "text", delta: "çalışıyorum" });
  state = event(state, "n1", { type: "user_notice", id: "ntc_1", title: "Durum", message: " Derleme bitti ", at: "2026-12-09T10:00:00Z" });
  state = event(state, "t2", { type: "text", delta: "devam" });
  assert.deepEqual(state.items.map((item) => item.kind), ["text", "user_notice", "text"]);
  assert.deepEqual(state.items[1], { id: "n1", kind: "user_notice", text: "Derleme bitti", noticeId: "ntc_1", title: "Durum", at: "2026-12-09T10:00:00Z" });
  assert.equal(state.items[0].text, "çalışıyorum");
});

test("a user_notice keeps only what it carries; one without a message adds nothing; a replay adds nothing", () => {
  const bare = event(emptyTranscript, "n1", { type: "user_notice", id: "ntc_1", message: "bitti" }).items[0];
  assert.deepEqual(bare, { id: "n1", kind: "user_notice", text: "bitti", noticeId: "ntc_1" });
  assert.equal(event(emptyTranscript, "n2", { type: "user_notice", id: "ntc_2", message: "  " }).items.length, 0);
  assert.equal(event(emptyTranscript, "n3", { type: "user_notice", id: "ntc_3" }).items.length, 0);
  let state = event(emptyTranscript, "n1", { type: "user_notice", id: "ntc_1", message: "bitti" });
  state = event(state, "n1-again", { type: "user_notice", id: "ntc_1", message: "bitti" });
  assert.equal(state.items.length, 1);
});

test("a user_notice survives the wire round trip", () => {
  const state = event(emptyTranscript, "n1", { type: "user_notice", id: "ntc_1", title: "Durum", message: "bitti", at: "2026-12-09T10:00:00Z" });
  const wire = toWire(state.items);
  assert.deepEqual(wire[0], { id: "n1", kind: "user_notice", text: "bitti", tool: null,
    input: { notice_id: "ntc_1", title: "Durum", at: "2026-12-09T10:00:00Z" }, output: null, is_error: null,
    cost_usd: null, input_tokens: null, output_tokens: null });
  const back = fromWire(JSON.parse(JSON.stringify(wire)));
  assert.equal(back[0].kind, "user_notice");
  assert.equal(back[0].text, "bitti");
  assert.equal(back[0].noticeId, "ntc_1");
  assert.equal(back[0].title, "Durum");
  assert.equal(back[0].at, "2026-12-09T10:00:00Z");
  // A stored notice without its extras reads as its text alone.
  const plain = fromWire([{ id: "n2", kind: "user_notice", text: "eski", tool: null, input: null, output: null, is_error: null,
    cost_usd: null, input_tokens: null, output_tokens: null }]);
  assert.equal(plain[0].text, "eski");
  assert.equal(plain[0].noticeId, undefined);
});

// H7.3e-3: the row the backend writes for a running automation's notice (rules.service.ts, recordNotice).
const automationNotice = (source: unknown) => ({ id: "routine-notice:34:ntc_0123456789abcdef", kind: "user_notice", text: "Yarısı bitti", tool: null,
  input: { notice_id: "ntc_0123456789abcdef", title: "Durum", at: "2026-12-10T09:00:00.000Z", source }, output: null, is_error: null,
  cost_usd: null, input_tokens: null, output_tokens: null });

test("a stored automation notice keeps which automation sent it", () => {
  const wire = automationNotice({ kind: "automation", id: 7, name: "Sabah özeti" });
  const [item] = fromWire([wire]);
  assert.deepEqual(item, { id: wire.id, kind: "user_notice", text: "Yarısı bitti", input: wire.input, noticeId: "ntc_0123456789abcdef",
    title: "Durum", at: "2026-12-10T09:00:00.000Z", source: { kind: "automation", id: 7, name: "Sabah özeti" } });
  assert.deepEqual(toWire([item])[0], wire);
  assert.equal(automationSourceLine(item), "Otomasyon: Sabah özeti");
});

test("an automation's name is one clean line; a deleted rule's empty name leaves the kind", () => {
  const line = (name: string) => automationSourceLine(fromWire([automationNotice({ kind: "automation", id: 7, name })])[0]);
  assert.equal(line(" Sabah\n\u{202E}özeti "), "Otomasyon: Sabah özeti");
  assert.equal(line(""), "Otomasyon");
  assert.equal([...line("a".repeat(200))].length, "Otomasyon: ".length + 80);
});

test("a malformed source is ignored, the notice is not", () => {
  for (const source of [undefined, null, "automation", 5, [], {}, { kind: "automation" }, { kind: "automation", id: "7", name: "x" },
    { kind: "automation", id: 0, name: "x" }, { kind: "automation", id: 1.5, name: "x" }, { kind: "automation", id: 7, name: {} },
    { kind: "owner", id: 7, name: "x" }]) {
    const [item] = fromWire([automationNotice(source)]);
    assert.equal(item.source, undefined, JSON.stringify(source));
    assert.equal(automationSourceLine(item), "");
    assert.equal(item.text, "Yarısı bitti");
  }
});

// H7.3c-1: files the model handed to the person (SendFileToUser).
const USER_FILE = { type: "user_file", id: "fil_1", caption: " Haftalık rapor ", at: "2026-12-10T10:00:00Z", files: [
  { attachment_id: "a1", name: "rapor.pdf", mime: "application/pdf", size: 2048 },
  { attachment_id: "a2", name: "grafik.png", mime: "image/png", size: 10 },
  { attachment_id: "a3", name: "veri.csv", mime: "text/plain; charset=utf-8", size: 3 },
] };

test("a user_file event is a user_file item holding its files as attachments, between the text before and after it", () => {
  let state = event(emptyTranscript, "t1", { type: "text", delta: "hazır" });
  state = event(state, "f1", USER_FILE);
  state = event(state, "t2", { type: "text", delta: "devam" });
  assert.deepEqual(state.items.map((item) => item.kind), ["text", "user_file", "text"]);
  assert.deepEqual(state.items[1], { id: "f1", kind: "user_file", fileId: "fil_1", caption: "Haftalık rapor", at: "2026-12-10T10:00:00Z",
    attachments: [
      { id: "a1", name: "rapor.pdf", kind: "pdf", mime: "application/pdf", size: 2048 },
      { id: "a2", name: "grafik.png", kind: "image", mime: "image/png", size: 10 },
      { id: "a3", name: "veri.csv", kind: "text", mime: "text/plain; charset=utf-8", size: 3 },
    ] });
  // A replay adds nothing.
  assert.equal(event(state, "f1-again", USER_FILE), state);
});

test("a user_file keeps only files it can read; one with none adds nothing", () => {
  for (const files of [undefined, "x", [], [null, {}, { attachment_id: "a1" }, { attachment_id: "", name: "a", mime: "x", size: 1 }]]) {
    assert.equal(event(emptyTranscript, "f1", { type: "user_file", id: "fil_1", files }), emptyTranscript);
  }
  const ok = { attachment_id: "a1", name: "a.txt", mime: "text/plain", size: 1 };
  const item = event(emptyTranscript, "f1", { type: "user_file", files: [{ ...ok, size: -1 }, ok, ok] }).items[0];
  assert.deepEqual(item, { id: "f1", kind: "user_file", attachments: [{ id: "a1", name: "a.txt", kind: "text", mime: "text/plain", size: 1 }] });
});

test("a user_file survives the wire round trip", () => {
  const item = event(emptyTranscript, "f1", USER_FILE).items[0];
  const wire = toWire([item]);
  assert.deepEqual(wire[0], { id: "f1", kind: "user_file", text: null, tool: null,
    input: { file_id: "fil_1", caption: "Haftalık rapor", at: "2026-12-10T10:00:00Z" }, output: null, is_error: null,
    cost_usd: null, input_tokens: null, output_tokens: null, attachments: item.attachments });
  const back = fromWire(JSON.parse(JSON.stringify(wire)))[0];
  for (const key of ["id", "kind", "fileId", "caption", "at", "attachments"] as const) assert.deepEqual(back[key], item[key]);
  assert.deepEqual(toWire([back]), wire);
});

// Stored rows are not checked by the type system. The item stays (a client counts the rows it has saved); only the
// fields that are not strings are emptied.
test("a malformed stored user_notice keeps its place and loses only its malformed fields", () => {
  const stored = (fields: object) => fromWire([{ id: "n1", kind: "user_notice", text: "bitti", tool: null, input: null, output: null,
    is_error: null, cost_usd: null, input_tokens: null, output_tokens: null, ...fields } as never]);
  for (const text of [{}, 5, [], true, null, undefined]) {
    const items = stored({ text });
    assert.equal(items.length, 1);
    assert.equal(items[0].text, "", JSON.stringify(text));
    assert.equal(toWire(items)[0].text, "");
  }
  for (const title of [[], {}, 5, ["x"]]) {
    const [item] = stored({ input: { notice_id: "ntc_1", title, at: 5 } });
    assert.equal(item.title, undefined);
    assert.equal(item.at, undefined);
    assert.equal(item.text, "bitti");
    assert.equal(item.noticeId, "ntc_1");
  }
  for (const input of [{}, { notice_id: 5 }, { notice_id: {} }, "x", [], null]) assert.equal(stored({ input })[0].noticeId, undefined);
  for (const id of [undefined, null, {}, 5, ""]) {
    const [item] = stored({ id });
    assert.ok(typeof item.id === "string" && item.id.length > 0, JSON.stringify(id));
  }
});

test("a malformed stored user_file keeps its place and loses only its malformed files and fields", () => {
  const stored = (fields: object) => fromWire([{ id: "f1", kind: "user_file", text: null, tool: null, input: null, output: null,
    is_error: null, cost_usd: null, input_tokens: null, output_tokens: null, ...fields } as never]);
  const ok = { id: "a1", name: "a.txt", kind: "text", mime: "text/plain", size: 1 };
  for (const attachments of [undefined, null, {}, "x", 5, true]) {
    const items = stored({ attachments });
    assert.equal(items.length, 1);
    assert.deepEqual(items[0].attachments, [], String(JSON.stringify(attachments)));
    assert.equal(toWire(items).length, 1);
  }
  const broken = [null, 5, "x", [], {}, { ...ok, id: 5 }, { ...ok, name: {} }, { ...ok, mime: 5 }, { ...ok, mime: undefined },
    { ...ok, size: "1" }, { ...ok, size: -1 }];
  assert.deepEqual(stored({ attachments: [...broken, ok] })[0].attachments, [ok]);
  // A kind the client does not know is read from the type, as for a live event.
  assert.deepEqual(stored({ attachments: [{ ...ok, kind: {}, mime: "image/png" }] })[0].attachments,
    [{ ...ok, kind: "image", mime: "image/png" }]);
  for (const caption of [[], {}, 5, ["x"]]) {
    const [item] = stored({ input: { file_id: "fil_1", caption, at: 5 }, attachments: [ok] });
    assert.equal(item.caption, undefined);
    assert.equal(item.at, undefined);
    assert.equal(item.fileId, "fil_1");
    assert.deepEqual(item.attachments, [ok]);
  }
  for (const input of [{}, { file_id: 5 }, "x", [], null]) assert.equal(stored({ input })[0].fileId, undefined);
  for (const text of [{}, 5, []]) assert.equal(stored({ text })[0].text, undefined, JSON.stringify(text));
  for (const id of [undefined, null, {}, 5, ""]) {
    const [item] = stored({ id });
    assert.ok(typeof item.id === "string" && item.id.length > 0, JSON.stringify(id));
  }
});

// H7.3d-1: a page the model shows the person (Artifact).
const ART = "art_0123456789abcdef";
const PAGE_1 = "aZ09-_".padEnd(32, "x");
const PAGE_2 = "b".repeat(32);
// What the gateway never makes (fix round 1): another shape of id, a number past the last version, a page too large.
const BAD_ARTIFACT_IDS = ["bad", "art_1", `${ART}0`, ART.toUpperCase(), ` ${ART}`, `${ART}\n`, "../x"];
const BAD_PAGE_IDS = ["x", "a1", `${PAGE_1}x`, `${PAGE_2.slice(1)}/`, `${PAGE_2}\n`];
const BAD_SIZES = [0, -1, 1.5, "1", 2 * 1024 * 1024 + 1];
const BAD_VERSIONS = [0, -1, 1.5, "1", 51];
const USER_ARTIFACT = { type: "user_artifact", id: "uar_1", artifact_id: ART, version: 2, title: " Satış 10/12 ",
  attachment_id: PAGE_1, size: 2048, at: "2026-12-10T10:00:00Z" };
const ARTIFACT_PAGE = { id: PAGE_1, name: "Satış 10_12.html", kind: "text", mime: "text/html", size: 2048 };

test("a user_artifact event is a user_artifact item holding its page as an attachment, between the text before and after it", () => {
  let state = event(emptyTranscript, "t1", { type: "text", delta: "hazır" });
  state = event(state, "p1", USER_ARTIFACT);
  state = event(state, "t2", { type: "text", delta: "devam" });
  assert.deepEqual(state.items.map((item) => item.kind), ["text", "user_artifact", "text"]);
  assert.deepEqual(state.items[1], { id: "p1", kind: "user_artifact", publishId: "uar_1", artifactId: ART, version: 2, title: "Satış 10/12",
    at: "2026-12-10T10:00:00Z", attachments: [ARTIFACT_PAGE] });
  // A replay adds nothing; the next version of the same artifact is an item of its own.
  assert.equal(event(state, "p1-again", USER_ARTIFACT), state);
  const next = event(state, "p2", { ...USER_ARTIFACT, id: "uar_2", version: 3, attachment_id: PAGE_2 });
  assert.deepEqual(next.items.filter((item) => item.kind === "user_artifact").map((item) => [item.artifactId, item.version]), [[ART, 2], [ART, 3]]);
});

test("a user_artifact that does not name a version and its page adds nothing", () => {
  for (const broken of [{ artifact_id: undefined }, { artifact_id: " " }, { artifact_id: 5 }, { version: 0 }, { version: 1.5 }, { version: "2" },
    { version: undefined }, { attachment_id: "" }, { attachment_id: {} }, { title: " " }, { title: 5 }, { size: undefined },
    ...BAD_ARTIFACT_IDS.map((artifact_id) => ({ artifact_id })), ...BAD_PAGE_IDS.map((attachment_id) => ({ attachment_id })),
    ...BAD_VERSIONS.map((version) => ({ version })), ...BAD_SIZES.map((size) => ({ size }))]) {
    assert.equal(event(emptyTranscript, "p1", { ...USER_ARTIFACT, ...broken } as never), emptyTranscript, JSON.stringify(broken));
  }
  for (const last of [{ version: 1 }, { version: 50 }, { size: 1 }, { size: 2 * 1024 * 1024 }]) {
    assert.equal(event(emptyTranscript, "p1", { ...USER_ARTIFACT, ...last }).items.length, 1, JSON.stringify(last));
  }
  const { id: _id, at: _at, ...bare } = USER_ARTIFACT;
  assert.deepEqual(event(emptyTranscript, "p1", bare).items[0],
    { id: "p1", kind: "user_artifact", artifactId: ART, version: 2, title: "Satış 10/12", attachments: [ARTIFACT_PAGE] });
});

test("a user_artifact survives the wire round trip", () => {
  const item = event(emptyTranscript, "p1", USER_ARTIFACT).items[0];
  const wire = toWire([item]);
  assert.deepEqual(wire[0], { id: "p1", kind: "user_artifact", text: null, tool: null,
    input: { artifact_id: ART, publish_id: "uar_1", version: 2, title: "Satış 10/12", at: "2026-12-10T10:00:00Z" }, output: null, is_error: null,
    cost_usd: null, input_tokens: null, output_tokens: null, attachments: item.attachments });
  const back = fromWire(JSON.parse(JSON.stringify(wire)))[0];
  for (const key of ["id", "kind", "publishId", "artifactId", "version", "title", "at", "attachments"] as const) assert.deepEqual(back[key], item[key]);
  assert.deepEqual(toWire([back]), wire);
});

test("a malformed stored user_artifact keeps its place and loses only its malformed page and fields", () => {
  const ok = { id: PAGE_1, name: "a.html", kind: "text", mime: "text/html", size: 1 };
  const input = { artifact_id: ART, publish_id: "uar_1", version: 1, title: "Rapor", at: "2026-12-10T10:00:00Z" };
  const stored = (fields: object) => {
    const items = fromWire([{ id: "p1", kind: "user_artifact", text: null, tool: null, input, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null, attachments: [ok], ...fields } as never]);
    assert.equal(items.length, 1);
    assert.equal(toWire(items).length, 1);
    return items[0];
  };
  for (const attachments of [undefined, null, {}, "x", 5, [null], [{ ...ok, id: 5 }],
    ...BAD_PAGE_IDS.map((id) => [{ ...ok, id }]), ...BAD_SIZES.map((size) => [{ ...ok, size }])]) {
    assert.deepEqual(stored({ attachments }).attachments, [], String(JSON.stringify(attachments)));
  }
  // One page, whatever was stored.
  assert.deepEqual(stored({ attachments: [null, { ...ok, id: "a1" }, ok, { ...ok, id: PAGE_2 }] }).attachments, [ok]);
  // A page that is no version of an artifact is none.
  for (const broken of [...BAD_ARTIFACT_IDS.map((artifact_id) => ({ artifact_id })), ...BAD_VERSIONS.map((version) => ({ version }))]) {
    const item = stored({ input: { ...input, ...broken } });
    assert.deepEqual([item.attachments, item.title], [[], "Rapor"], JSON.stringify(broken));
    assert.equal("version" in broken ? item.version : item.artifactId, undefined, JSON.stringify(broken));
  }
  for (const broken of ["x", null]) assert.deepEqual(stored({ input: broken }).attachments, []);
  for (const [key, field] of [["artifact_id", "artifactId"], ["publish_id", "publishId"], ["version", "version"], ["title", "title"], ["at", "at"]] as const) {
    for (const value of [undefined, null, {}, [], true, " "]) {
      const item = stored({ input: { ...input, [key]: value } });
      assert.equal(item[field], undefined, `${key} ${JSON.stringify(value)}`);
      assert.equal(key === "title" ? item.artifactId : item.title, key === "title" ? ART : "Rapor");
    }
  }
  for (const broken of ["x", [], null, 5]) assert.equal(stored({ input: broken }).artifactId, undefined);
  for (const text of [{}, 5, []]) assert.equal(stored({ text }).text, undefined);
  for (const id of [undefined, null, {}, 5, ""]) assert.ok(nonEmptyString(stored({ id }).id), JSON.stringify(id));
});

const nonEmptyString = (value: unknown) => typeof value === "string" && value.length > 0;

// What an older client does with what it does not know, fixed here so a new event or item never breaks one: the
// reducer passes an unknown event by, and an unknown stored kind comes back as it was (the desktop draws nothing
// for it) without failing the rest.
test("an unknown event changes nothing and an unknown stored item does not break the transcript", () => {
  const state = event(emptyTranscript, "t1", { type: "text", delta: "a" });
  assert.equal(event(state, "x1", { type: "user_notice_v2", id: "ntc_9", message: "yeni" }), state);
  assert.equal(event(state, "x2", { type: "some_future_event" }), state);
  const back = fromWire([
    { id: "u1", kind: "some_future_item", text: "?", tool: null, input: { anything: 1 }, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null },
    { id: "t1", kind: "text", text: "a", tool: null, input: null, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null },
  ]);
  assert.deepEqual(back.map((item) => item.kind), ["some_future_item", "text"]);
  assert.equal(back[1].text, "a");
  assert.equal(toWire(back).length, 2);
});

// H7.2d: an automation's accepted result is a stored text item that names its source, in its input.
test("a stored text item reads the automation source of its input and writes it back unchanged", () => {
  const input = { source: { kind: "automation", id: 7, name: "Derleme" } };
  const wire = { id: "routine-result:3", kind: "text", text: "Derleme temiz.\n\n- 3 test", tool: null, input, output: null,
    is_error: null, cost_usd: null, input_tokens: null, output_tokens: null };
  const [item] = fromWire([wire]);
  assert.deepEqual(item.source, { kind: "automation", id: 7, name: "Derleme" });
  assert.equal(item.kind, "text");
  assert.equal(item.text, "Derleme temiz.\n\n- 3 test");
  assert.equal(automationSourceLine(item), "Otomasyon: Derleme");
  assert.deepEqual(toWire([item])[0], wire);
});

test("a stored text item without a valid source is the item it always was, byte for byte", () => {
  for (const input of [null, undefined, {}, { source: null }, { source: { kind: "automation", id: 0, name: "x" } },
    { source: { kind: "other", id: 1, name: "x" } }, { source: { kind: "automation", id: 1 } }, "metin", [1]]) {
    const wire = { id: "t1", kind: "text", text: "merhaba", tool: null, input: input ?? null, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null };
    const [item] = fromWire([wire]);
    assert.equal("source" in item, false, JSON.stringify(input));
    assert.equal(JSON.stringify(item), JSON.stringify({ id: "t1", kind: "text", text: "merhaba", input: input ?? null,
      costUsd: null }), JSON.stringify(input));
    assert.equal(JSON.stringify(toWire([item])), JSON.stringify([wire]), JSON.stringify(input));
  }
});

test("only a text item takes a source from its input; another kind does not", () => {
  const input = { source: { kind: "automation", id: 7, name: "Derleme" } };
  for (const kind of ["thinking", "error", "user"]) {
    const [item] = fromWire([{ id: "x", kind, text: "t", input } as never]);
    assert.equal("source" in item, false, kind);
  }
});
