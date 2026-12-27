/** @vitest-environment jsdom */
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  ACCOUNT_GAP_MS, AUTO_RESUME_GRACE_MS, EARLY_FIRE_TOLERANCE_MS, MAX_LATE_MS, MAX_RESUME_HORIZON_MS, cancelResume, decideResumeFire,
  dropAccountResumes, dropSupersededResumes, failResume, forgetChatResumes, getResumeIntent, listResumeIntents, markResumeFired,
  reloadResumeIntents, rescheduleResume, resumeClockStep, runResumeClock, scheduleResume, type ResumeFireContext, type ResumeIntent,
} from "@/lib/usage-limit-resume";

const NOW = Date.parse("2026-11-29T10:00:00Z");
const RESET = NOW + 3_600_000;
const plan = (chatKey = "session:1", limitId = "e1", extra: Partial<Parameters<typeof scheduleResume>[0]> = {}) =>
  scheduleResume({ chatKey, limitId, resetsAt: RESET, source: "provider", kind: "resend", account: "claude-1", ...extra }, NOW);

const ready: ResumeFireContext = { ready: true, chatExists: true, activeLimitId: "e1", sending: false, composerBusy: false,
  queueBusy: false, canSend: true, hasMessage: true, kind: "resend" };

describe("resume intents", () => {
  beforeEach(() => { window.localStorage.clear(); reloadResumeIntents(); });
  afterEach(() => { vi.useRealTimers(); });

  it("is kept in localStorage: another chat on screen or an app restart does not lose it", () => {
    plan();
    reloadResumeIntents();
    const intent = getResumeIntent("session:1", "e1");
    expect(intent).toMatchObject({ status: "scheduled", fireAt: RESET + AUTO_RESUME_GRACE_MS, kind: "resend", account: "claude-1" });
  });

  it("refuses a reset in the past or closer than 30 seconds", () => {
    expect(scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: NOW + 29_000, source: "provider", kind: "resend" }, NOW)).toBeNull();
    expect(scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: NOW - 1, source: "provider", kind: "resend" }, NOW)).toBeNull();
    expect(listResumeIntents()).toHaveLength(0);
  });

  it("switching it off is permanent, also for a card that never had one", () => {
    plan();
    cancelResume("session:1", "e1", NOW);
    reloadResumeIntents();
    expect(getResumeIntent("session:1", "e1")?.status).toBe("cancelled");
    // A card that never had one keeps the choice as a valid record (its plan), so it survives a reload.
    cancelResume("session:2", "e9", NOW, { resetsAt: RESET, source: "provider", kind: "resend" });
    reloadResumeIntents();
    expect(getResumeIntent("session:2", "e9")?.status).toBe("cancelled");
    // Without a plan nothing could send: nothing is stored.
    cancelResume("session:3", "e9", NOW);
    expect(getResumeIntent("session:3", "e9")).toBeUndefined();
    // The clock never wakes a cancelled one.
    expect(resumeClockStep(listResumeIntents(), RESET + AUTO_RESUME_GRACE_MS + 1).due).toHaveLength(0);
  });

  it("wakes at its time, once; marks it stale when woken more than an hour late", () => {
    plan();
    const fireAt = RESET + AUTO_RESUME_GRACE_MS;
    expect(resumeClockStep(listResumeIntents(), NOW)).toMatchObject({ due: [], stale: [], wakeAt: fireAt });
    expect(runResumeClock(fireAt + 1)).toBeUndefined();
    expect(getResumeIntent("session:1", "e1")?.status).toBe("due");
    expect(markResumeFired("session:1", "e1", fireAt + 2)).toBe(true);
    // Fires once.
    expect(markResumeFired("session:1", "e1", fireAt + 3)).toBe(false);
    window.localStorage.clear(); reloadResumeIntents();
    plan();
    runResumeClock(fireAt + MAX_LATE_MS + 1);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("stale");
  });

  it("wakes one account's intents one at a time", () => {
    plan("session:1", "e1");
    plan("session:2", "e2");
    plan("session:3", "e3", { account: "claude-2" });
    const fireAt = RESET + AUTO_RESUME_GRACE_MS;
    runResumeClock(fireAt);
    expect(listResumeIntents().map((intent) => intent.status)).toEqual(["due", "scheduled", "due"]);
    expect(resumeClockStep(listResumeIntents(), fireAt + 1).wakeAt).toBe(fireAt + ACCOUNT_GAP_MS);
    runResumeClock(fireAt + ACCOUNT_GAP_MS);
    expect(getResumeIntent("session:2", "e2")?.status).toBe("due");
  });

  it("a resume that hit the limit again drops the account's other waiting intents, with the reason", () => {
    plan("session:1", "e1");
    plan("session:2", "e2");
    plan("session:3", "e3", { account: "claude-2" });
    dropAccountResumes("account:claude-1", "session:1", "aynı hesaptaki başka bir otomatik devam yine limite takıldı", NOW);
    expect(getResumeIntent("session:2", "e2")).toMatchObject({ status: "failed", reason: expect.stringContaining("yine limite") });
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    expect(getResumeIntent("session:3", "e3")?.status).toBe("scheduled");
  });

  it("a new message in the chat drops the intent; deleting the chat forgets it", () => {
    plan();
    dropSupersededResumes("session:1", "e1", "x", NOW);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    dropSupersededResumes("session:1", null, "sohbete yeni mesaj yazıldı", NOW);
    expect(getResumeIntent("session:1", "e1")).toMatchObject({ status: "failed", reason: "sohbete yeni mesaj yazıldı" });
    plan("session:4", "e4");
    forgetChatResumes("session:4", NOW);
    expect(getResumeIntent("session:4", "e4")).toBeUndefined();
  });

  it("checks everything right before it sends", () => {
    const intent = plan()!;
    const at = intent.fireAt + 1;
    expect(decideResumeFire(intent, ready, at)).toEqual({ action: "send" });
    const failures: [Partial<ResumeFireContext>, string][] = [
      [{ activeLimitId: "e2" }, "yeni bir mesaj"],
      [{ activeLimitId: null }, "yeni bir mesaj"],
      [{ sending: true }, "süren bir tur"],
      [{ composerBusy: true }, "yazı alanında"],
      [{ queueBusy: true }, "kuyrukta"],
      [{ chatExists: false }, "bulunamadı"],
      [{ hasMessage: false }, "mesaj bulunamadı"],
    ];
    for (const [change, reason] of failures) {
      const decision = decideResumeFire(intent, { ...ready, ...change }, at);
      expect(decision.action, JSON.stringify(change)).toBe("fail");
      expect(decision.action === "fail" && decision.reason).toContain(reason);
    }
    // A continue needs no message.
    expect(decideResumeFire(intent, { ...ready, kind: "continue", hasMessage: false }, at)).toEqual({ action: "send" });
    // Still loading or not able to send yet: waits.
    expect(decideResumeFire(intent, { ...ready, ready: false }, at)).toEqual({ action: "wait" });
    expect(decideResumeFire(intent, { ...ready, canSend: false }, at)).toEqual({ action: "wait" });
    // More than an hour late: asks instead.
    expect(decideResumeFire(intent, ready, intent.fireAt + MAX_LATE_MS + 1)).toEqual({ action: "stale" });
  });

  it("ignores broken stored entries", () => {
    window.localStorage.setItem("amadeus.v2.usage-limit.resume-intents", JSON.stringify([{ chatKey: "x" }, "y",
      { ...(plan() as ResumeIntent) }]));
    reloadResumeIntents();
    expect(listResumeIntents()).toHaveLength(1);
    failResume("session:1", "e1", "neden", NOW);
    expect(getResumeIntent("session:1", "e1")?.reason).toBe("neden");
  });

  // Fix 1, item 2: only a trusted source and a sane time survive the load; a broken store is no intents.
  it("drops stored intents whose source is not trusted or whose fields or times do not hold up", () => {
    const good = { ...(plan() as ResumeIntent), status: "due" } as unknown as Record<string, unknown>;
    const { createdAt: _created, ...noCreated } = good;
    const { source: _source, ...noSource } = good;
    const bad: unknown[] = [
      { ...good, source: "estimate" }, { ...good, source: "guess" }, { ...good, source: "none", status: "cancelled" },
      noCreated, noSource, { ...good, fireAt: String(good.fireAt) }, { ...good, fireAt: Number.NaN }, { ...good, kind: "other" },
      { ...good, account: 7 },
      // Before it was made, before its reset, or beyond the horizon.
      { ...good, fireAt: NOW - 1, resetsAt: NOW - 1 - AUTO_RESUME_GRACE_MS },
      { ...good, fireAt: RESET - 1 },
      { ...good, resetsAt: NOW + MAX_RESUME_HORIZON_MS, fireAt: NOW + MAX_RESUME_HORIZON_MS + AUTO_RESUME_GRACE_MS },
    ];
    for (const entry of bad) {
      window.localStorage.setItem("amadeus.v2.usage-limit.resume-intents", JSON.stringify([entry]));
      reloadResumeIntents();
      expect(listResumeIntents(), JSON.stringify(entry)).toHaveLength(0);
    }
    for (const raw of ["[{\"chatKey\":", "not json", "{}", "null"]) {
      window.localStorage.setItem("amadeus.v2.usage-limit.resume-intents", raw);
      reloadResumeIntents();
      expect(() => listResumeIntents()).not.toThrow();
      expect(listResumeIntents()).toHaveLength(0);
      expect(runResumeClock(RESET + AUTO_RESUME_GRACE_MS + 1)).toBeUndefined();
    }
    window.localStorage.setItem("amadeus.v2.usage-limit.resume-intents", JSON.stringify([good]));
    reloadResumeIntents();
    expect(listResumeIntents()).toHaveLength(1);
  });

  it("never schedules an untrusted source, and checks source and time again right before sending", () => {
    expect(scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: RESET, source: "estimate", kind: "resend" }, NOW)).toBeNull();
    expect(scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: NOW + MAX_RESUME_HORIZON_MS, source: "provider", kind: "resend" }, NOW)).toBeNull();
    const intent = plan()!;
    const at = intent.fireAt + 1;
    expect(decideResumeFire(intent, ready, at)).toEqual({ action: "send" });
    for (const tampered of [{ ...intent, source: "estimate" }, { ...intent, source: "" }, { ...intent, fireAt: intent.createdAt - 1 },
      { ...intent, fireAt: Number.NaN }]) {
      const decision = decideResumeFire(tampered, ready, at);
      expect(decision.action, JSON.stringify(tampered)).toBe("fail");
    }
    expect(decideResumeFire({ ...intent, source: "estimate" }, ready, at))
      .toEqual({ action: "fail", reason: "sıfırlanma saatinin kaynağı güvenilir değil" });
  });

  // Fix 2, item 1: an intent whose time has not come is never sent, and is not lost.
  it("loads a stored due intent whose time is still ahead as scheduled", () => {
    const intent = plan()!;
    window.localStorage.setItem("amadeus.v2.usage-limit.resume-intents", JSON.stringify([{ ...intent, status: "due" }]));
    vi.useFakeTimers({ now: NOW });
    reloadResumeIntents();
    expect(getResumeIntent("session:1", "e1")).toMatchObject({ status: "scheduled", fireAt: intent.fireAt });
    expect(runResumeClock(NOW)).toBe(intent.fireAt);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    runResumeClock(intent.fireAt);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("due");
    // Its time has come: loaded as it was stored.
    vi.setSystemTime(intent.fireAt);
    reloadResumeIntents();
    expect(getResumeIntent("session:1", "e1")?.status).toBe("due");
  });

  it("does not send before its time (a clock set back), and sends on time", () => {
    plan();
    const fireAt = RESET + AUTO_RESUME_GRACE_MS;
    runResumeClock(fireAt);
    const due = getResumeIntent("session:1", "e1")!;
    for (const now of [NOW, fireAt - EARLY_FIRE_TOLERANCE_MS - 1]) {
      expect(decideResumeFire(due, ready, now)).toEqual({ action: "early" });
      // Early comes before the chat's checks: a busy composer does not close it either.
      expect(decideResumeFire(due, { ...ready, composerBusy: true }, now)).toEqual({ action: "early" });
    }
    // A timer a little early, and on time.
    expect(decideResumeFire(due, ready, fireAt - EARLY_FIRE_TOLERANCE_MS)).toEqual({ action: "send" });
    expect(decideResumeFire(due, ready, fireAt)).toEqual({ action: "send" });
    rescheduleResume("session:1", "e1", NOW);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    // Only a due one goes back.
    cancelResume("session:1", "e1", NOW);
    rescheduleResume("session:1", "e1", NOW);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("cancelled");
  });
});
