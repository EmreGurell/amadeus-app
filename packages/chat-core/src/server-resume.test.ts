import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test, { mock } from "node:test";
import {
  AFTER_FIRE_POLL_MS, createServerResumePoller, itemsHoldTurn, MISSING_POLL_MS, nextServerResumePoll, parseServerResume,
  SERVER_RESUME_PROMPT, SERVER_RESUME_REASON_TEXT, serverResumeCardModel, serverResumeOpenerItem, turnIdOfItemId,
  turnItemId, type ServerResume, type ServerResumeView,
} from "./server-resume.ts";
import { findActiveUsageLimit } from "./usage-limit.ts";

const repo = new URL("../../../", import.meta.url);
const LIMIT = "turn-ap-00000000000000a1";

const raw = (over: Record<string, unknown> = {}) => ({
  chat_id: "c1", conversation_id: "chat-7", limit_turn_id: LIMIT, status: "armed", fire_at: "2026-12-02T11:00:00Z",
  retry_at: "2026-12-02T11:00:00Z", retry_source: "provider", unattended: false, asks_approval: true,
  client_message_id: `resume:${LIMIT}`, revision: 3, created_at: "2026-12-02T08:00:00Z", changed_at: "2026-12-02T08:00:00Z",
  ...over,
});
const resume = (over: Record<string, unknown> = {}) => parseServerResume(raw(over))!;
const view = (over: Partial<ServerResumeView> = {}): ServerResumeView => ({
  loaded: true, resume: resume(), unreachable: false, busy: false, awaitingApproval: false, ...over,
});
const flush = async () => { for (let i = 0; i < 20; i += 1) await Promise.resolve(); };
const format = { clock: (date: Date) => date.toISOString().slice(11, 16), countdown: (ms: number) => `${Math.round(ms / 60_000)} dk` };

test("the continue message is the gateway's and the desktop's", () => {
  const go = readFileSync(new URL("internal/httpapi/chat_resume.go", repo), "utf8");
  assert.ok(go.includes(`const chatResumePrompt = "${SERVER_RESUME_PROMPT}"`));
  const desktop = readFileSync(new URL("apps/dashboard-v2/src/lib/usage-limit-resume.ts", repo), "utf8");
  assert.ok(desktop.includes(`export const CONTINUE_PROMPT = "${SERVER_RESUME_PROMPT}";`));
});

test("every reason code the gateway writes has a text", () => {
  const go = readFileSync(new URL("internal/httpapi/chat_resume.go", repo), "utf8")
    + readFileSync(new URL("internal/chatresume/intent.go", repo), "utf8");
  const codes = [...go.matchAll(/(?:resumeReason|resumeNote|Reason)[A-Za-z]*\s*=\s*"([a-z_]+)"/g)].map((match) => match[1]!);
  assert.ok(codes.length > 30);
  for (const code of codes) assert.ok(Object.hasOwn(SERVER_RESUME_REASON_TEXT, code), code);
});

test("an intent is parsed; a malformed one is dropped", () => {
  const parsed = resume();
  assert.equal(parsed.limitTurnId, LIMIT);
  assert.equal(parsed.conversationId, "chat-7");
  assert.equal(parsed.asksApproval, true);
  assert.equal(parseServerResume(raw({ status: "nope" })), null);
  assert.equal(parseServerResume(raw({ revision: "3" })), null);
  assert.equal(parseServerResume(null), null);
});

test("turn ids: item ids, checkpoints, the opener", () => {
  assert.equal(turnItemId(LIMIT, 4), `turn:${LIMIT}:4`);
  assert.equal(turnIdOfItemId(`turn:${LIMIT}:4`), LIMIT);
  assert.equal(turnIdOfItemId("turn:turn-ap-xyz:4"), null);
  assert.equal(turnIdOfItemId("abc"), null);
  assert.ok(itemsHoldTurn([{ id: "u1" }, { id: `turn:${LIMIT}:9` }], LIMIT));
  assert.ok(itemsHoldTurn([{ id: "u1", input: { _amadeusTurn: { id: LIMIT, seq: 3, settled: true } } }], LIMIT));
  assert.ok(!itemsHoldTurn([{ id: "u1" }, { id: "turn:turn-ap-00000000000000b2:1" }], LIMIT));
  assert.ok(!itemsHoldTurn([{ id: "x" }], "not-a-turn"));
  assert.deepEqual(serverResumeOpenerItem(`resume:${LIMIT}`), { id: `resume:${LIMIT}`, kind: "user", text: SERVER_RESUME_PROMPT,
    input: { auto_resume: "continue" } });
  assert.equal(serverResumeOpenerItem("resume:x"), null);
});

test("card states (the same table the desktop draws)", () => {
  const now = Date.parse("2026-12-02T10:00:00Z");
  const card = (v: ServerResumeView, followUp = false) => serverResumeCardModel(v, now, format, { followUp });
  assert.match(card(view()).note!, /11:00'de sunucu otomatik devam ettirecek · 60 dk kaldı/);
  assert.deepEqual(card(view()).auto, { enabled: true, disabled: false });
  assert.equal(card(view({ unreachable: true })).auto?.disabled, true);
  assert.ok(card(view({ resume: resume({ asks_approval: false }) })).permission);
  assert.equal(card(view({ resume: resume({ status: "blocked", asks_approval: false }) })).note,
    "Saat geldi ama gönderilmedi: kimse yokken devam izni yok");
  assert.equal(card(view({ resume: resume({ status: "fired", fired_turn_id: "turn-ap-00000000000000b2" }) })).note,
    "Sunucu otomatik devam ettirdi");
  assert.equal(card(view({ resume: resume({ status: "cancelled", reason: "new_turn_started" }) })).note,
    "Otomatik devam kapandı: sohbete yeni mesaj yazıldı");
  assert.equal(card(view({ resume: null })).note, "Sıfırlanma saati kesin değil; sunucu otomatik devam kurmadı, elle yeniden dene");
  assert.equal(card(view({ resume: resume({ status: "stale" }) })).resumeNow, true);
  assert.match(card(view({ resume: resume({ status: "failed", reason: "brand_new" }) })).note!, /bilinmeyen bir neden/);
});

test("reading schedule", () => {
  const now = Date.parse("2026-12-02T10:00:00Z");
  const counters = { missing: 0, errors: 0, afterFire: 0, firing: 0 };
  assert.equal(nextServerResumePoll({ loaded: true, resume: null, unreachable: false }, counters, now, true), MISSING_POLL_MS[0]);
  assert.equal(nextServerResumePoll({ loaded: true, resume: null, unreachable: false }, counters, now, false), null);
  assert.equal(nextServerResumePoll({ loaded: true, resume: resume({ status: "firing" }), unreachable: false }, counters, now, true), AFTER_FIRE_POLL_MS);
  assert.equal(nextServerResumePoll({ loaded: true, resume: resume({ status: "fired" }), unreachable: false }, counters, now, true), null);
});

test("the reader stops without a timer left behind", async () => {
  mock.timers.enable({ apis: ["setTimeout"], now: Date.parse("2026-12-02T10:00:00Z") });
  try {
    let reads = 0;
    const views: ServerResumeView[] = [];
    const poller = createServerResumePoller({ limitTurnId: LIMIT, live: true, now: () => Date.now(),
      list: async () => { reads += 1; return [] as ServerResume[]; }, onChange: (v) => views.push(v) });
    poller.start();
    await flush();
    assert.equal(reads, 1);
    mock.timers.tick(MISSING_POLL_MS[0]);
    await flush();
    assert.equal(reads, 2);
    poller.stop();
    mock.timers.tick(60_000);
    assert.equal(reads, 2);
  } finally {
    mock.timers.reset();
  }
});

test("the active limit is found and its turn opener told", () => {
  const items = [
    { id: "u1", kind: "user", text: "yaz" },
    { id: `turn:${LIMIT}:3`, kind: "text", text: "yarım" },
    { id: `turn:${LIMIT}:4`, kind: "error", text: "limit", code: "usage_limit" },
  ];
  const limit = findActiveUsageLimit(items);
  assert.equal(limit?.id, `turn:${LIMIT}:4`);
  assert.equal(limit?.partial, true);
  assert.equal(limit?.user?.id, "u1");
  assert.equal(findActiveUsageLimit([...items, { id: "u2", kind: "user", text: "yeni" }]), null);
  const followUp = findActiveUsageLimit([{ id: `resume:${LIMIT}`, kind: "user", text: SERVER_RESUME_PROMPT, input: { auto_resume: "continue" } },
    { id: "turn:turn-ap-00000000000000b2:2", kind: "error", text: "limit", code: "usage_limit" }]);
  assert.equal(followUp?.followUp, true);
});
