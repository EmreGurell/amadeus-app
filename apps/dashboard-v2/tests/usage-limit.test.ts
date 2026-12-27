import { describe, expect, it } from "vitest";
import { cardLimitInfo, classifyUsageLimit, findActiveUsageLimit, formatCountdown, formatUsageReset,
  readAutoResumeEnabled, usageLimitTitle, writeAutoResumeEnabled } from "@/lib/usage-limit";

const now = new Date("2026-10-27T20:00:00Z"); // 23:00 Europe/Istanbul (UTC+3)

describe("classifyUsageLimit positives", () => {
  it.each([
    "You've hit your session limit · resets 1am (Europe/Istanbul)",
    "You’ve hit your weekly limit · resets Oct 30, 2pm (Europe/Istanbul)",
    "You've hit your org's monthly usage limit",
    "You've reached your usage limit.",
    "5-hour limit reached ∙ resets 3pm (UTC)",
    "Claude AI usage limit reached|1793000000",
    "rate limit hit mid-stream",
    "Error: rate_limit_error",
    "429 Too Many Requests",
    "HTTP 429",
    "status: 429",
    "You exceeded your current quota, please check your plan",
    "insufficient_quota",
    "Too many requests, slow down",
    "Rate limited by provider",
  ])("matches %s", (text) => {
    expect(classifyUsageLimit(text, { now })).not.toBeNull();
  });

  it("matches on a structured code even with a generic message", () => {
    expect(classifyUsageLimit("Bir hata oluştu", { code: "rate_limit_error" })).not.toBeNull();
  });
});

describe("classifyUsageLimit negatives", () => {
  it.each([
    "",
    "Yanıt tamamlanmadan akış kapandı.",
    "Authentication failed",
    "Tur zaman aşımına uğradı",
    "You've hit your context limit",
    "Maximum token limit exceeded for this message",
    "File size limit is 10MB",
    "Error 4290 in module",
    "port 14290 refused",
    "limit",
    "Bilinmeyen hata",
    "Yanıt akışı durduruldu.",
    "Dosya sayısı limiti aşıldı",
  ])("ignores %j", (text) => {
    expect(classifyUsageLimit(text, { now })).toBeNull();
  });

  it("ignores null, undefined and unrelated codes", () => {
    expect(classifyUsageLimit(undefined)).toBeNull();
    expect(classifyUsageLimit(null)).toBeNull();
    expect(classifyUsageLimit("boom", { code: "authentication_failed" })).toBeNull();
  });
});

describe("brand", () => {
  it("prefers the caller's brand, else infers from wording, else leaves it out", () => {
    expect(classifyUsageLimit("rate limit hit mid-stream", { brand: "codex" })?.brand).toBe("codex");
    expect(classifyUsageLimit("Claude AI usage limit reached|1793000000")?.brand).toBe("claude");
    expect(classifyUsageLimit("rate limit hit mid-stream")?.brand).toBeUndefined();
  });
});

describe("reset time", () => {
  it("resolves a wall-clock time in the named zone to the next occurrence", () => {
    const result = classifyUsageLimit("You've hit your session limit · resets 1am (Europe/Istanbul)", { now });
    expect(result?.resetsAt?.toISOString()).toBe("2026-10-27T22:00:00.000Z");
    expect(result?.resetsAtAbsolute).toBeUndefined();
  });

  it("rolls to the next day when the time already passed today", () => {
    const result = classifyUsageLimit("limit reached ∙ resets 3pm (UTC) rate limit", { now });
    expect(result?.resetsAt?.toISOString()).toBe("2026-10-28T15:00:00.000Z");
  });

  it("handles minutes and dated forms", () => {
    expect(classifyUsageLimit("rate limit, resets 2:30pm (UTC)", { now })?.resetsAt?.toISOString()).toBe("2026-10-28T14:30:00.000Z");
    expect(classifyUsageLimit("You've hit your weekly limit · resets Oct 30, 2pm (Europe/Istanbul)", { now })?.resetsAt?.toISOString())
      .toBe("2026-10-30T11:00:00.000Z");
  });

  it("reads an epoch as an absolute time", () => {
    const result = classifyUsageLimit("Claude AI usage limit reached|1793000000", { now });
    expect(result?.resetsAt?.getTime()).toBe(1793000000 * 1000);
    expect(result?.resetsAtAbsolute).toBe(true);
  });

  it("does not guess without a zone, with a bad zone or a bare number", () => {
    expect(classifyUsageLimit("You've hit your session limit · resets 1am", { now })?.resetsAt).toBeUndefined();
    expect(classifyUsageLimit("You've hit your session limit · resets 1am (Nowhere/Land)", { now })?.resetsAt).toBeUndefined();
    expect(classifyUsageLimit("rate limit, resets 5 (UTC)", { now })?.resetsAt).toBeUndefined();
    expect(classifyUsageLimit("rate limit hit mid-stream", { now })?.resetsAt).toBeUndefined();
  });
});

describe("copy", () => {
  it("titles by brand", () => {
    expect(usageLimitTitle("claude")).toBe("Claude kullanım limiti doldu");
    expect(usageLimitTitle("codex")).toBe("Codex kullanım limiti doldu");
    expect(usageLimitTitle()).toBe("Kullanım limiti doldu");
    expect(usageLimitTitle("unknown")).toBe("Kullanım limiti doldu");
  });

  it("formats relative time with the clock", () => {
    const base = new Date(2026, 9, 27, 12, 0);
    expect(formatUsageReset(new Date(2026, 9, 27, 15, 0), base)).toBe("yaklaşık 3 saat sonra · 15:00");
    expect(formatUsageReset(new Date(2026, 9, 27, 12, 20), base)).toBe("20 dk sonra · 12:20");
    expect(formatUsageReset(new Date(2026, 9, 27, 11, 0), base)).toBe("11:00");
  });
});

describe("active usage limit and auto-resume", () => {
  const user = { id: "u", kind: "user", text: "merhaba" };
  const limit = { id: "e", kind: "error", text: "rate limit hit mid-stream" };

  it("finds a trailing limit error with its user message", () => {
    expect(findActiveUsageLimit([user, limit])).toMatchObject({ id: "e", user });
    expect(findActiveUsageLimit([user, limit, { id: "d", kind: "done" }])).toMatchObject({ id: "e", user });
  });

  it("is gone once anything follows the error, and ignores other errors", () => {
    expect(findActiveUsageLimit([user, limit, { id: "u2", kind: "user", text: "x" }])).toBeNull();
    expect(findActiveUsageLimit([user, { id: "g", kind: "error", text: "Yanıt tamamlanmadan akış kapandı." }])).toBeNull();
    expect(findActiveUsageLimit([user, limit, { id: "s", kind: "stopped" }])).toBeNull();
  });

  it("does not attribute the failure to an older, answered message", () => {
    const found = findActiveUsageLimit([user, { id: "t", kind: "text", text: "yanıt" }, { id: "d", kind: "done" }, limit]);
    expect(found?.id).toBe("e");
    expect(found?.user).toBeUndefined();
  });

  it("draws the card from structured fields; payment and auth failures are not limits even with limit wording", () => {
    const structured = { id: "e2", kind: "error", text: "boom", code: "usage_limit", retryAt: "2026-10-27T11:00:00Z", retrySource: "provider" };
    expect(findActiveUsageLimit([user, structured])?.id).toBe("e2");
    expect(findActiveUsageLimit([user, { id: "p", kind: "error", text: "rate limit hit mid-stream", errorClass: "payment_required" }])).toBeNull();
    expect(findActiveUsageLimit([user, { id: "a", kind: "error", text: "429 Too Many Requests", errorClass: "auth" }])).toBeNull();
    // The old regex fallback still works for stored errors without fields.
    expect(findActiveUsageLimit([user, limit])?.item).toBe(limit);
  });

  it("survives a generic terminal error that follows the limit in the same turn", () => {
    const trailing = { id: "x", kind: "error", text: "exit code 1: boom" };
    expect(findActiveUsageLimit([user, limit, trailing])?.id).toBe("e");
    expect(findActiveUsageLimit([user, { id: "g", kind: "error", text: "boom" }, trailing])).toBeNull();
  });

  it("tells a turn that ran nothing from one with tools or a partial answer, and marks a resumed turn", () => {
    expect(findActiveUsageLimit([user, limit])?.partial).toBe(false);
    expect(findActiveUsageLimit([user, { id: "t", kind: "text", text: "  " }, limit])?.partial).toBe(false);
    expect(findActiveUsageLimit([user, { id: "t", kind: "text", text: "yarım" }, limit])?.partial).toBe(true);
    expect(findActiveUsageLimit([user, { id: "b", kind: "tool", tool: "Bash" }, limit])?.partial).toBe(true);
    expect(findActiveUsageLimit([user, limit])?.followUp).toBe(false);
    const resumed = { id: "u2", kind: "user", text: "devam", input: { auto_resume: "continue" } };
    expect(findActiveUsageLimit([user, limit, resumed, { id: "e3", kind: "error", text: "rate limit hit mid-stream" }])?.followUp).toBe(true);
  });

  it("trusts a text time only when it can be placed", () => {
    const at = new Date("2026-10-27T10:00:00Z");
    const wall = { id: "w", kind: "error", text: "You've hit your session limit · resets 1am (UTC)" };
    expect(cardLimitInfo(wall, { live: true, observedAt: at })?.source).toBe("provider");
    expect(cardLimitInfo(wall, { live: false, observedAt: at })?.resetsAt).toBeUndefined();
    const epoch = { id: "p", kind: "error", text: "Claude AI usage limit reached|1793000000" };
    expect(cardLimitInfo(epoch, { live: false, observedAt: at })?.source).toBe("provider");
    const estimate = { id: "s", kind: "error", text: "x", code: "usage_limit", retryAt: "2026-10-27T11:00:00Z", retrySource: "estimate" };
    expect(cardLimitInfo(estimate, { live: true, observedAt: at })?.source).toBe("estimate");
  });

  it("formats a countdown and persists the preference with a default of on", () => {
    expect(formatCountdown(3 * 3_600_000 + 12 * 60_000)).toBe("3 sa 12 dk");
    expect(formatCountdown(125_000)).toBe("2 dk 05 sn");
    expect(formatCountdown(0)).toBe("0 sn");
    window.localStorage.clear();
    expect(readAutoResumeEnabled()).toBe(true);
    writeAutoResumeEnabled(false);
    expect(readAutoResumeEnabled()).toBe(false);
    writeAutoResumeEnabled(true);
    expect(readAutoResumeEnabled()).toBe(true);
  });
});
