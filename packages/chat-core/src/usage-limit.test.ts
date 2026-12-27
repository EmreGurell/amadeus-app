import assert from "node:assert/strict";
import test from "node:test";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type StreamEvent, type TranscriptState, type WireItem } from "./transcript.ts";
import { autoResumeKindOf, classifyUsageLimit, formatCountdown, isTrustedRetrySource, isWakeupTurn, limitKindLabel, usageLimitOf } from "./usage-limit.ts";

const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });

const LIMIT: StreamEvent = {
  type: "error", message: "You've hit your session limit · resets 1am (Europe/Istanbul)", code: "usage_limit",
  error_class: "rate_limited", retry_at: "2026-11-29T22:00:00Z", retry_source: "provider", limit_window: "five_hour",
  brand: "claude", account: "claude-2", has_fallback: false,
};

test("a structured limit error copies every field onto the error item", () => {
  const item = event(emptyTranscript, "e1", LIMIT).items[0];
  assert.deepEqual(item, { id: "e1", kind: "error", text: LIMIT.message, code: "usage_limit", errorClass: "rate_limited",
    retryAt: "2026-11-29T22:00:00Z", retrySource: "provider", limitWindow: "five_hour", brand: "claude",
    account: "claude-2", hasFallback: false });
});

test("the code of a non-limit error is copied too (it used to be dropped)", () => {
  const item = event(emptyTranscript, "e1", { type: "error", message: "Authentication failed", code: "authentication_failed" }).items[0];
  assert.equal(item?.code, "authentication_failed");
  assert.equal(usageLimitOf(item), null);
});

test("limit fields survive toWire / fromWire, next to anything already in input", () => {
  const items = event(emptyTranscript, "e1", LIMIT).items;
  const wire = JSON.parse(JSON.stringify(toWire([{ ...items[0]!, input: { checkpoint: 3 } }]))) as WireItem[];
  assert.deepEqual(wire[0]?.input, { checkpoint: 3, code: "usage_limit", error_class: "rate_limited",
    retry_at: "2026-11-29T22:00:00Z", retry_source: "provider", limit_window: "five_hour", account: "claude-2",
    brand: "claude", has_fallback: false });
  const back = fromWire(wire)[0]!;
  assert.deepEqual([back.code, back.errorClass, back.retryAt, back.retrySource, back.limitWindow, back.brand, back.account, back.hasFallback],
    ["usage_limit", "rate_limited", "2026-11-29T22:00:00Z", "provider", "five_hour", "claude", "claude-2", false]);
  // A second round trip writes the same row.
  assert.deepEqual(toWire(fromWire(wire)), wire.map((row) => ({ ...row })));
});

test("an old stored error without fields reads as before", () => {
  const back = fromWire([{ id: "e1", kind: "error", text: "You've hit your session limit · resets 1am (UTC)", tool: null,
    input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null }])[0]!;
  assert.equal(back.code, undefined);
  assert.equal(back.errorClass, undefined);
  assert.equal(back.text, "You've hit your session limit · resets 1am (UTC)");
  // Still a limit, by its wording.
  assert.equal(usageLimitOf(back)?.structured, false);
});

test("usageLimitOf: structured fields win; account failures are never a limit", () => {
  const item = event(emptyTranscript, "e1", LIMIT).items[0];
  const info = usageLimitOf(item)!;
  assert.equal(info.structured, true);
  assert.equal(info.source, "provider");
  assert.equal(info.resetsAt?.toISOString(), "2026-11-29T22:00:00.000Z");
  assert.equal(info.account, "claude-2");
  assert.equal(info.hasFallback, false);
  // Even a limit-sounding message is not a limit when the class says payment / auth.
  for (const errorClass of ["payment_required", "auth"]) {
    const failed = event(emptyTranscript, "e1", { type: "error", message: "429 rate limit", error_class: errorClass }).items[0];
    assert.equal(usageLimitOf(failed), null, errorClass);
  }
  // H3.2c's exhausted error (class, no code): a limit, its time an estimate.
  const native = event(emptyTranscript, "e1", { type: "error", message: "x", error_class: "quota_exhausted", retry_at: "2026-11-29T22:00:00Z" }).items[0];
  assert.deepEqual([usageLimitOf(native)?.structured, usageLimitOf(native)?.source], [true, "estimate"]);
  // A structured limit without a time has no source.
  const noTime = event(emptyTranscript, "e1", { type: "error", message: "x", code: "usage_limit", retry_at: "0001-01-01T00:00:00Z" }).items[0];
  assert.equal(usageLimitOf(noTime)?.resetsAt, undefined);
  assert.equal(usageLimitOf(noTime)?.source, undefined);
});

test("trusted sources and plain-language kinds", () => {
  assert.deepEqual(["provider", "usage_window", "retry_after", "estimate", undefined].map(isTrustedRetrySource), [true, true, true, false, false]);
  assert.equal(limitKindLabel({ limitWindow: "five_hour" }), "5 saatlik oturum limiti");
  assert.equal(limitKindLabel({ limitWindow: "weekly" }), "haftalık limit");
  assert.equal(limitKindLabel({ errorClass: "quota_exhausted" }), "kota");
  assert.equal(limitKindLabel({}), undefined);
  assert.equal(formatCountdown(65_000), "1 dk 05 sn");
});

test("the legacy text match still knows the confirmed wording", () => {
  assert.ok(classifyUsageLimit("You've hit your session limit · resets 1am (Europe/Istanbul)"));
  assert.equal(classifyUsageLimit("Claude AI usage limit reached|1793000000")?.resetsAtAbsolute, true);
  assert.equal(classifyUsageLimit("You've hit your context limit"), null);
});

test("a wakeup turn is told apart from a limit resume (H7.2c)", () => {
  const wake = { kind: "user", input: { auto_resume: "wakeup" } };
  assert.equal(isWakeupTurn(wake), true);
  // The limit-resume reader must not take it: the mobile app labels that one "Otomatik devam".
  assert.equal(autoResumeKindOf(wake), undefined);
  assert.equal(isWakeupTurn({ kind: "user", input: { auto_resume: "continue" } }), false);
  assert.equal(isWakeupTurn({ kind: "user" }), false);
  assert.equal(isWakeupTurn({ kind: "text", input: { auto_resume: "wakeup" } }), false);
  assert.equal(isWakeupTurn(undefined), false);
});

test("a sub-agent result wake turn is neither a limit resume nor a ScheduleWakeup (H6.1d)", () => {
  // The gateway marks it input.auto_resume "subagent_result"; a client that does not know the kind shows the plain
  // line ("Yardımcı bot sonucu: ...") and no caption, and must not take it for a resume that changes a failed turn's meaning.
  const wake = { kind: "user", input: { auto_resume: "subagent_result" } };
  assert.equal(autoResumeKindOf(wake), undefined);
  assert.equal(isWakeupTurn(wake), false);
});
