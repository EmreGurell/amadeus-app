import { readFileSync } from "node:fs";
import path from "node:path";
import { ApiError } from "@/lib/api";
import {
  AFTER_FIRE_POLL_MS, AFTER_FIRE_POLLS, ARMED_MAX_WAIT_MS, ERROR_POLL_MS, FIRE_SETTLE_MS, MISSING_POLL_MS,
  SERVER_RESUME_COMPOSER_HINT, SERVER_RESUME_NOT_KEPT, SERVER_RESUME_REASON_TEXT, SERVER_RESUME_UNATTENDED_WARNING,
  DELETE_CANCEL_TIMEOUT_MS, cancelServerResumesForChat, createServerResumePoller, ensureServerOwnsResume, limitTurnIdOf,
  nextServerResumePoll, parseServerResume, serverResumeKnown,
  resetServerResumeCapabilityForTests, serverOwnsResume, serverResumeCardModel, serverResumeReasonText,
  serverResumeRefusalText, type ServerResume, type ServerResumeView,
} from "@/lib/chat-resume-server";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";
import { CONTINUE_PROMPT, listResumeIntents, reloadResumeIntents, scheduleResume } from "@/lib/usage-limit-resume";

const mocks = vi.hoisted(() => ({ json: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json }));

const LIMIT = "turn-ap-0123456789abcdef";
const T0 = Date.parse("2026-12-01T10:00:00Z");
const meta = (...capabilities: string[]) => ({ api_version: 1, min_client_api: 1, capabilities, gateway_version: "x" });

function resume(over: Partial<ServerResume> = {}): ServerResume {
  return { chatId: "chat-rec", conversationId: "chat-5", limitTurnId: LIMIT, status: "armed", fireAt: T0 + 3_600_000,
    retryAt: T0 + 3_585_000, retrySource: "provider", unattended: false, asksApproval: true,
    clientMessageId: `resume:${LIMIT}`, revision: 1, changedAt: T0, ...over };
}
const view = (over: Partial<ServerResumeView> = {}): ServerResumeView =>
  ({ loaded: true, resume: resume(), unreachable: false, busy: false, awaitingApproval: false, ...over });
const fmt = { clock: (d: Date) => d.toISOString().slice(11, 16), countdown: (ms: number) => `${Math.round(ms / 60_000)} dk` };
const card = (v: ServerResumeView, followUp = false) => serverResumeCardModel(v, T0, fmt, { followUp });

beforeEach(() => {
  localStorage.clear();
  reloadResumeIntents();
  resetSessionSlotsForTests();
  resetServerResumeCapabilityForTests();
  mocks.json.mockReset();
});

describe("capability per target", () => {
  it("never asks this Mac's gateway, even when it would say yes", async () => {
    mocks.json.mockResolvedValue(meta("chat.resume"));
    expect(await ensureServerOwnsResume("local")).toBe(false);
    expect(await ensureServerOwnsResume(null)).toBe(false);
    expect(serverOwnsResume("local")).toBe(false);
    expect(mocks.json).not.toHaveBeenCalled();
  });

  it("reads each server's meta once, by target, and caches the answer", async () => {
    mocks.json.mockImplementation(async (_s: string, _m: string, p: string, _b: unknown, _t: unknown, _i: unknown, target: string) => {
      expect(p).toBe("/v1/meta");
      return target === "srv-yes" ? meta("chat.stream", "chat.resume") : meta("chat.stream");
    });
    expect(await ensureServerOwnsResume("srv-yes")).toBe(true);
    expect(await ensureServerOwnsResume("srv-no")).toBe(false);
    await ensureServerOwnsResume("srv-yes");
    expect(mocks.json).toHaveBeenCalledTimes(2);
    expect(serverOwnsResume("srv-yes")).toBe(true);
    expect(serverOwnsResume("srv-no")).toBe(false);
  });

  it("an unreadable meta is no capability (today's behaviour); a later read can find it", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.json.mockRejectedValueOnce(new ApiError(0, "offline"));
    expect(await ensureServerOwnsResume("srv")).toBe(false);
    mocks.json.mockResolvedValueOnce(meta("chat.resume"));
    expect(await ensureServerOwnsResume("srv", Date.now() + 31_000)).toBe(true);
    warn.mockRestore();
  });

  it("once a server said yes, a failed read keeps it (the app's clock never takes over again)", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.json.mockResolvedValueOnce(meta("chat.resume"));
    await ensureServerOwnsResume("srv");
    mocks.json.mockRejectedValueOnce(new ApiError(502, "down"));
    expect(await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000)).toBe(true);
    warn.mockRestore();
  });

  // Fix 1, item 1: only a valid meta changes what is known.
  it("yes, then a broken 200 (not a meta): still yes, and no intent of the app's own comes back", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.json.mockResolvedValueOnce(meta("chat.resume"));
    expect(await ensureServerOwnsResume("srv")).toBe(true);
    for (const broken of [{ api_version: "1", capabilities: [] }, { api_version: 1, min_client_api: 1, capabilities: "chat.resume" },
      null, "ok", []]) {
      mocks.json.mockResolvedValueOnce(broken);
      expect(await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000)).toBe(true);
      expect(serverOwnsResume("srv")).toBe(true);
      // A broken answer is a failed read: asked again after the short pause, not the long one.
      mocks.json.mockResolvedValueOnce(broken);
      await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000);
    }
    warn.mockRestore();
  });

  it("yes, then a network failure: still yes", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.json.mockResolvedValueOnce(meta("chat.resume"));
    await ensureServerOwnsResume("srv");
    mocks.json.mockRejectedValueOnce(new ApiError(0, "offline"));
    expect(await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000)).toBe(true);
    mocks.json.mockRejectedValueOnce(new ApiError(404, "no meta"));
    expect(await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000)).toBe(true);
    expect(serverOwnsResume("srv")).toBe(true);
    warn.mockRestore();
  });

  it("yes, then a valid no (the switch turned off): no", async () => {
    mocks.json.mockResolvedValueOnce(meta("chat.resume"));
    await ensureServerOwnsResume("srv");
    mocks.json.mockResolvedValueOnce(meta("chat.stream"));
    expect(await ensureServerOwnsResume("srv", Date.now() + 6 * 60_000)).toBe(false);
    expect(serverOwnsResume("srv")).toBe(false);
  });

  it("a broken 200 from a server never heard from: no (today's behaviour), known", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.json.mockResolvedValueOnce({ hello: "world" });
    expect(serverResumeKnown("srv")).toBe(false);
    expect(await ensureServerOwnsResume("srv")).toBe(false);
    expect(serverResumeKnown("srv")).toBe(true);
    warn.mockRestore();
  });

  it("drops the app's own intents for that server's chats, unsent; other chats keep theirs", async () => {
    const remote = encodeSessionId("srv", 5), other = encodeSessionId("srv2", 5);
    const plan = { resetsAt: Date.now() + 3_600_000, source: "provider", kind: "continue" as const };
    scheduleResume({ chatKey: `session:${remote}`, limitId: "a", ...plan });
    scheduleResume({ chatKey: `session:${other}`, limitId: "b", ...plan });
    scheduleResume({ chatKey: "session:7", limitId: "c", ...plan });
    mocks.json.mockImplementation(async (...args: unknown[]) => args[6] === "srv" ? meta("chat.resume") : meta());
    await ensureServerOwnsResume("srv");
    await ensureServerOwnsResume("srv2");
    expect(listResumeIntents().map((intent) => intent.limitId).sort()).toEqual(["b", "c"]);
  });
});

describe("parsing", () => {
  it("reads the gateway's view and drops what is not one", () => {
    expect(parseServerResume({ chat_id: "c", limit_turn_id: LIMIT, status: "fired", fire_at: "2026-12-01T11:00:15Z",
      retry_at: "2026-12-01T11:00:00Z", retry_source: "provider", unattended: false, asks_approval: false, revision: 3,
      fired_turn_id: "turn-ap-1", client_message_id: `resume:${LIMIT}`, reason: "resume_hit_limit", changed_at: "2026-12-01T11:00:16Z" }))
      .toMatchObject({ status: "fired", asksApproval: false, firedTurnId: "turn-ap-1", reason: "resume_hit_limit", revision: 3 });
    expect(parseServerResume({ chat_id: "c", limit_turn_id: LIMIT, status: "weird", fire_at: "x", revision: 1 })).toBeNull();
    expect(parseServerResume(null)).toBeNull();
  });

  it("matches the card to its limit by the limit error's turn id, else the opener's checkpoint, else nothing", () => {
    expect(limitTurnIdOf({ item: { id: `turn:${LIMIT}:12` } })).toBe(LIMIT);
    expect(limitTurnIdOf({ item: { id: "x" }, user: { input: { _amadeusTurn: { id: LIMIT, seq: 3, settled: true } } } })).toBe(LIMIT);
    expect(limitTurnIdOf({ item: { id: "3c2d6a" } })).toBeNull();
    expect(limitTurnIdOf({ item: { id: "turn:recovery-1:2" } })).toBeNull();
  });
});

describe("plain Turkish for every code", () => {
  // Every code the gateway writes on an intent or answers with (VPS-1b report §2, fix 1).
  const reasons = ["interrupted", "account_failed", "fire_panic", "not_started", "late", "new_turn_started", "not_requested",
    "resume_hit_limit", "superseded", "recipe_unreadable", "chat_not_found", "chat_busy", "target_changed", "folder_changed",
    "folder_missing", "history_unsaved", "account_changed", "no_account", "project_not_found", "project_unavailable",
    "chat_conflict", "invalid_request", "not_found", "upstream_unavailable", "unavailable", "start_failed",
    "unattended_required", "cancelled", "approval_mode_unreadable", "reset_time_untrusted", "reset_too_soon",
    "reset_too_far", "no_session", "recipe_too_large", "record_unreadable", "not_recorded"];

  it.each(reasons)("%s has its own text and never shows the code", (code) => {
    const text = serverResumeReasonText(code);
    expect(SERVER_RESUME_REASON_TEXT[code]).toBe(text);
    expect(text).not.toContain(code);
  });

  it("the gateway's reason codes are all in the table", () => {
    const go = readFileSync(path.join(__dirname, "../../../internal/httpapi/chat_resume.go"), "utf8")
      + readFileSync(path.join(__dirname, "../../../internal/chatresume/intent.go"), "utf8");
    const codes = [...go.matchAll(/(?:resumeReason|resumeNote|Reason)[A-Za-z]*\s*=\s*"([a-z_]+)"/g)].map((match) => match[1]!);
    expect(codes.length).toBeGreaterThan(30);
    for (const code of codes) expect(Object.keys(SERVER_RESUME_REASON_TEXT)).toContain(code);
  });

  it("an unknown code gets the general text", () => {
    expect(serverResumeReasonText("brand_new_code")).toBe("bilinmeyen bir neden");
    expect(serverResumeReasonText(undefined)).toBe("bilinmeyen bir neden");
    expect(serverResumeRefusalText("brand_new_code")).toBe("Otomatik devam değiştirilemedi");
    expect(serverResumeRefusalText("resume_obsolete")).toContain("yeni mesaj");
    expect(serverResumeRefusalText("reset_time_untrusted")).toBe("Otomatik devam kurulamadı: sıfırlanma saati kesin değil");
  });

  it("the gateway's continue message is the app's", () => {
    const go = readFileSync(path.join(__dirname, "../../../internal/httpapi/chat_resume.go"), "utf8");
    expect(go).toContain(`const chatResumePrompt = "${CONTINUE_PROMPT}"`);
  });
});

describe("card states", () => {
  it("armed: time, closed app, how it is cancelled, the switch on", () => {
    const model = card(view());
    expect(model.note).toContain("11:00'de sunucu otomatik devam ettirecek");
    expect(model.note).toContain("Uygulama kapalı olsa da sunucu devam ettirir");
    expect(model.note).toContain(SERVER_RESUME_COMPOSER_HINT);
    expect(model.auto).toEqual({ enabled: true, disabled: false });
    expect(model.permission).toBeUndefined();
    expect(model.warning).toBeNull();
  });

  it("cancelled, not requested: switch off, can be turned on", () => {
    const model = card(view({ resume: resume({ status: "cancelled", reason: "not_requested" }) }));
    expect(model.auto).toEqual({ enabled: false, disabled: false });
    expect(model.note).toContain("açarsan sunucu saat gelince devam ettirir");
  });

  it("cancelled by the person: switch off, can be turned on again", () => {
    const model = card(view({ resume: resume({ status: "cancelled", reason: "cancelled" }) }));
    expect(model.auto).toEqual({ enabled: false, disabled: false });
    expect(model.note).toBe("Otomatik devam kapalı");
  });

  it("cancelled by a new message: no switch", () => {
    const model = card(view({ resume: resume({ status: "cancelled", reason: "new_turn_started" }) }));
    expect(model.auto).toBeUndefined();
    expect(model.note).toContain("sohbete yeni mesaj yazıldı");
  });

  it("armed in an approval-free chat: warning and the permission switch, which can be taken back", () => {
    const off = card(view({ resume: resume({ asksApproval: false }) }));
    expect(off.warning).toBe(SERVER_RESUME_UNATTENDED_WARNING);
    expect(off.permission).toEqual({ granted: false, disabled: false });
    expect(off.note).toContain("İzin vermezsen saat gelince gönderilmez");
    const on = card(view({ resume: resume({ asksApproval: false, unattended: true }) }));
    expect(on.permission).toEqual({ granted: true, disabled: false });
  });

  it("blocked: offers the permission with a plain warning", () => {
    const model = card(view({ resume: resume({ status: "blocked", reason: "unattended_required", asksApproval: false }) }));
    expect(model.permission).toEqual({ granted: false, disabled: false });
    expect(model.warning).toContain("kimse yokken devam etmesi için bu sohbete ayrıca izin ver");
    expect(model.auto).toBeUndefined();
  });

  it("fired, fired and limited again, fired and waiting on an approval", () => {
    expect(card(view({ resume: resume({ status: "fired", firedTurnId: "turn-ap-2" }) })).note).toBe("Sunucu otomatik devam ettirdi");
    expect(card(view({ resume: resume({ status: "fired", reason: "resume_hit_limit" }) })).note).toContain("devam da limite takıldı");
    expect(card(view({ resume: resume({ status: "fired" }), awaitingApproval: true })).note).toContain("onay bekliyor");
  });

  it("failed: the reason in plain words; unknown code: the general text", () => {
    expect(card(view({ resume: resume({ status: "failed", reason: "chat_busy" }) })).note)
      .toBe("Otomatik devam gönderilemedi: sohbette süren bir tur vardı");
    expect(card(view({ resume: resume({ status: "failed", reason: "x_new" }) })).note)
      .toBe("Otomatik devam gönderilemedi: bilinmeyen bir neden");
  });

  it("stale: asks to continue now", () => {
    const model = card(view({ resume: resume({ status: "stale", reason: "late" }) }));
    expect(model.resumeNow).toBe(true);
    expect(model.auto).toBeUndefined();
  });

  it("no record: the reset time is not certain, retry by hand", () => {
    expect(card(view({ resume: null })).note).toBe(SERVER_RESUME_NOT_KEPT);
  });

  it("the resume itself hit the limit: this card comes off", () => {
    expect(card(view({ resume: null, followUpOf: resume({ status: "fired", reason: "resume_hit_limit" }) })).note)
      .toContain("bu kartta otomatik devam kapalı geldi");
    expect(card(view({ resume: null }), true).note).toContain("kapalı geldi");
  });

  it("unreachable: the last known state, a note, and the switches still", () => {
    const model = card(view({ unreachable: true, resume: resume({ asksApproval: false }) }));
    expect(model.note).toContain("11:00'de sunucu otomatik devam ettirecek");
    expect(model.note).toContain("Sunucuya ulaşılamadı");
    expect(model.auto).toEqual({ enabled: true, disabled: true });
    expect(model.permission).toEqual({ granted: false, disabled: true });
    expect(card(view({ unreachable: true, resume: null })).note).toBe("Sunucuya ulaşılamadı");
  });

  it("a refused change is said once on the card", () => {
    expect(card(view({ refusal: serverResumeRefusalText("resume_obsolete") })).note).toContain("bu otomatik devam açılamaz");
  });
});

describe("reading schedule", () => {
  afterEach(() => { vi.useRealTimers(); });

  function harness(list: () => Promise<ServerResume[]>, live = true) {
    const views: ServerResumeView[] = [];
    const poller = createServerResumePoller({ limitTurnId: LIMIT, live, list, onChange: (v) => views.push(v) });
    return { poller, views };
  }

  it("right after a limit: a few quick reads until the gateway's intent is there, then wakes after its time", async () => {
    vi.useFakeTimers({ now: T0 });
    const list = vi.fn<() => Promise<ServerResume[]>>().mockResolvedValueOnce([]).mockResolvedValueOnce([])
      .mockResolvedValue([resume({ fireAt: T0 + 3_600_000 })]);
    const { poller, views } = harness(list);
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    expect(list).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(MISSING_POLL_MS[0]);
    expect(list).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(MISSING_POLL_MS[1]);
    expect(list).toHaveBeenCalledTimes(3);
    expect(views.at(-1)!.resume?.status).toBe("armed");
    // Far off: read at most every ten minutes, then just after its time.
    await vi.advanceTimersByTimeAsync(ARMED_MAX_WAIT_MS);
    expect(list).toHaveBeenCalledTimes(4);
    poller.stop();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("a limit read from history with no intent is not read again", async () => {
    vi.useFakeTimers({ now: T0 });
    const list = vi.fn<() => Promise<ServerResume[]>>().mockResolvedValue([]);
    const { poller } = harness(list, false);
    poller.start();
    await vi.advanceTimersByTimeAsync(60_000);
    expect(list).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
    poller.stop();
  });

  it("around the fire time: just after it, then every few seconds until fired, bounded", async () => {
    vi.useFakeTimers({ now: T0 });
    const fireAt = T0 + 20_000;
    let status: ServerResume["status"] = "armed";
    const list = vi.fn(async () => [resume({ fireAt, status })]);
    const { poller, views } = harness(list);
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    await vi.advanceTimersByTimeAsync(20_000 + FIRE_SETTLE_MS - 1);
    expect(list).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(1);
    expect(list).toHaveBeenCalledTimes(2);
    status = "firing";
    await vi.advanceTimersByTimeAsync(AFTER_FIRE_POLL_MS);
    expect(list).toHaveBeenCalledTimes(3);
    status = "fired";
    await vi.advanceTimersByTimeAsync(AFTER_FIRE_POLL_MS);
    expect(views.at(-1)!.resume?.status).toBe("fired");
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(list).toHaveBeenCalledTimes(4);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("a gateway that never answers the fire stops being read after a bounded number of tries", async () => {
    vi.useFakeTimers({ now: T0 });
    const list = vi.fn(async () => [resume({ fireAt: T0 - 1_000, status: "firing" })]);
    const { poller } = harness(list);
    poller.start();
    await vi.advanceTimersByTimeAsync(60 * 60_000);
    expect(list).toHaveBeenCalledTimes(1 + AFTER_FIRE_POLLS);
    expect(vi.getTimerCount()).toBe(0);
    // A focus starts over.
    poller.refresh();
    await vi.advanceTimersByTimeAsync(AFTER_FIRE_POLL_MS);
    expect(list).toHaveBeenCalledTimes(3 + AFTER_FIRE_POLLS);
    poller.stop();
    expect(vi.getTimerCount()).toBe(0);
  });

  // Fix 1, item 5: "firing" with a fire time still ahead is read a bounded number of times too.
  it("firing with a fire time in the future stops after a bounded number of reads", async () => {
    vi.useFakeTimers({ now: T0 });
    const list = vi.fn(async () => [resume({ fireAt: T0 + 24 * 3_600_000, status: "firing" })]);
    const { poller } = harness(list);
    poller.start();
    await vi.advanceTimersByTimeAsync(60 * 60_000);
    expect(list).toHaveBeenCalledTimes(1 + AFTER_FIRE_POLLS);
    expect(vi.getTimerCount()).toBe(0);
    poller.stop();
  });

  it("the plan: firing counts on its own counter, whatever the fire time", () => {
    const firing = view({ resume: resume({ status: "firing", fireAt: T0 + 3_600_000 }) });
    expect(nextServerResumePoll(firing, { missing: 0, errors: 0, afterFire: 0, firing: 0 }, T0, true)).toBe(AFTER_FIRE_POLL_MS);
    expect(nextServerResumePoll(firing, { missing: 0, errors: 0, afterFire: 0, firing: AFTER_FIRE_POLLS }, T0, true)).toBeNull();
  });

  // Fix 1, item 8: focus events while a read is on its way start no second one.
  it("focus while a read is in flight: one request", async () => {
    vi.useFakeTimers({ now: T0 });
    let resolve!: (value: ServerResume[]) => void;
    const list = vi.fn(() => new Promise<ServerResume[]>((r) => { resolve = r; }));
    const { poller, views } = harness(list);
    poller.start();
    poller.focus();
    poller.focus();
    poller.focus();
    expect(list).toHaveBeenCalledTimes(1);
    resolve([resume()]);
    await vi.advanceTimersByTimeAsync(0);
    expect(views.at(-1)!.resume?.status).toBe("armed");
    // Settled: the next focus reads again.
    list.mockImplementation(async () => [resume()]);
    poller.focus();
    await vi.advanceTimersByTimeAsync(0);
    expect(list).toHaveBeenCalledTimes(2);
    poller.stop();
    expect(vi.getTimerCount()).toBe(0);
  });

  it("a failed read keeps the last state, retries a few times with a growing pause, then waits for a focus", async () => {
    vi.useFakeTimers({ now: T0 });
    const list = vi.fn<() => Promise<ServerResume[]>>().mockResolvedValueOnce([resume({ status: "blocked", asksApproval: false })])
      .mockRejectedValue(new ApiError(0, "offline"));
    const { poller, views } = harness(list);
    poller.start();
    await vi.advanceTimersByTimeAsync(0);
    poller.refresh();
    await vi.advanceTimersByTimeAsync(0);
    expect(views.at(-1)).toMatchObject({ unreachable: true, resume: { status: "blocked" } });
    for (const delay of ERROR_POLL_MS) await vi.advanceTimersByTimeAsync(delay);
    expect(list).toHaveBeenCalledTimes(2 + ERROR_POLL_MS.length);
    await vi.advanceTimersByTimeAsync(10 * 60_000);
    expect(list).toHaveBeenCalledTimes(2 + ERROR_POLL_MS.length);
    expect(vi.getTimerCount()).toBe(0);
  });

  it("stop() mid-read leaves no timer and no late update (unmount, another chat)", async () => {
    vi.useFakeTimers({ now: T0 });
    let resolve!: (value: ServerResume[]) => void;
    const list = vi.fn(() => new Promise<ServerResume[]>((r) => { resolve = r; }));
    const { poller, views } = harness(list);
    poller.start();
    poller.stop();
    resolve([resume()]);
    await vi.advanceTimersByTimeAsync(ARMED_MAX_WAIT_MS * 2);
    expect(views).toHaveLength(0);
    expect(vi.getTimerCount()).toBe(0);
  });
});

describe("deleting a chat", () => {
  it("cancels the chat's open intents on its server; the others are left alone", async () => {
    const sessionId = encodeSessionId("srv", 5);
    const cancel = vi.fn(async () => ({ ok: true as const, resume: resume({ status: "cancelled" }) }));
    await cancelServerResumesForChat(sessionId, {
      owns: () => true,
      list: async () => [resume({ limitTurnId: "turn-ap-1", conversationId: "chat-5" }),
        resume({ limitTurnId: "turn-ap-2", conversationId: "chat-5", status: "blocked" }),
        resume({ limitTurnId: "turn-ap-3", conversationId: "chat-5", status: "fired" }),
        resume({ limitTurnId: "turn-ap-4", conversationId: "chat-6" })],
      cancel,
    });
    expect(cancel.mock.calls).toEqual([["srv", "turn-ap-1"], ["srv", "turn-ap-2"]]);
  });

  it("sends DELETE to the chat's server", async () => {
    const sessionId = encodeSessionId("srv", 5);
    mocks.json.mockImplementation(async (_s: string, method: string, p: string) => {
      if (p === "/v1/meta") return meta("chat.resume");
      if (method === "GET" && p === "/v1/chat/resumes") return [{ chat_id: "c", conversation_id: "chat-5", limit_turn_id: LIMIT,
        status: "armed", fire_at: "2026-12-01T11:00:15Z", revision: 2 }];
      if (method === "DELETE") return { chat_id: "c", limit_turn_id: LIMIT, status: "cancelled", fire_at: "2026-12-01T11:00:15Z", revision: 3 };
      throw new Error(`unexpected ${method} ${p}`);
    });
    await ensureServerOwnsResume("srv");
    await cancelServerResumesForChat(sessionId);
    expect(mocks.json).toHaveBeenCalledWith("gateway", "DELETE", `/v1/chat/resumes/${LIMIT}`, undefined, undefined, undefined, "srv");
  });

  it("a failing route never stops the delete, and is logged", async () => {
    const warn = vi.fn();
    await expect(cancelServerResumesForChat(encodeSessionId("srv", 5), { owns: () => true,
      list: async () => { throw new ApiError(0, "offline"); }, warn })).resolves.toBeUndefined();
    expect(warn).toHaveBeenCalledTimes(1);
    await cancelServerResumesForChat(encodeSessionId("srv", 5), { owns: () => true,
      list: async () => [resume({ conversationId: "chat-5" })],
      cancel: async () => ({ ok: false, status: 503, code: "resume_unavailable" }), warn });
    expect(warn).toHaveBeenCalledTimes(2);
  });

  // Fix 1, item 6: the delete never waits on the capability.
  it("a server not known yet (its meta hangs): nothing is asked, the delete does not wait", async () => {
    mocks.json.mockImplementation(() => new Promise(() => {}));
    void ensureServerOwnsResume("srv");
    const list = vi.fn();
    const started = Date.now();
    await cancelServerResumesForChat(encodeSessionId("srv", 5), { list });
    expect(Date.now() - started).toBeLessThan(100);
    expect(list).not.toHaveBeenCalled();
  });

  it("a server known to own the resume whose route hangs: the delete waits at most the bound", async () => {
    vi.useFakeTimers({ now: T0 });
    const warn = vi.fn();
    let done = false;
    void cancelServerResumesForChat(encodeSessionId("srv", 5), { owns: () => true, list: () => new Promise(() => {}), warn })
      .then(() => { done = true; });
    await vi.advanceTimersByTimeAsync(DELETE_CANCEL_TIMEOUT_MS - 1);
    expect(done).toBe(false);
    await vi.advanceTimersByTimeAsync(1);
    expect(done).toBe(true);
    expect(warn).toHaveBeenCalledTimes(1);
    expect(vi.getTimerCount()).toBe(0);
    vi.useRealTimers();
  });

  it("a local chat, or a server without the capability, is never asked", async () => {
    const list = vi.fn();
    await cancelServerResumesForChat(5, { owns: () => true, list });
    await cancelServerResumesForChat(encodeSessionId("srv", 5), { owns: () => false, list });
    expect(list).not.toHaveBeenCalled();
  });
});
