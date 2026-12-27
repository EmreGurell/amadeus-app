/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { UsageLimitServerDock } from "@/components/app/usage-limit-server-dock";
import { ApiError } from "@/lib/api";
import { findActiveUsageLimit, writeAutoResumeEnabled } from "@/lib/usage-limit";
import { listResumeIntents, reloadResumeIntents } from "@/lib/usage-limit-resume";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";
import type { TranscriptItem } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ json: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const START = new Date("2026-12-01T10:00:00Z");
const LIMIT = "turn-ap-0123456789abcdef";
const FIRED = "turn-ap-fedcba9876543210";
const user: TranscriptItem = { id: "u1", kind: "user", text: "uzun iş" };
const tool: TranscriptItem = { id: `turn:${LIMIT}:2`, kind: "tool", tool: "Bash", text: "" };
const error: TranscriptItem = { id: `turn:${LIMIT}:3`, kind: "error", text: "limit", code: "usage_limit", errorClass: "rate_limited",
  retryAt: "2026-12-01T11:00:00Z", retrySource: "provider", brand: "claude", account: "acc-1" };

function wire(over: Record<string, unknown> = {}) {
  return { chat_id: "chat-rec", conversation_id: "chat-5", limit_turn_id: LIMIT, status: "armed", fire_at: "2026-12-01T11:00:15Z",
    retry_at: "2026-12-01T11:00:00Z", retry_source: "provider", brand: "claude", account: "acc-1", unattended: false,
    asks_approval: true, client_message_id: `resume:${LIMIT}`, revision: 1, created_at: "2026-12-01T10:00:00Z",
    changed_at: "2026-12-01T10:00:00Z", ...over };
}

let root: Root | undefined;
let container: HTMLDivElement;
let list: unknown[] | Error;
let puts: { path: string; body: unknown }[];
let putAnswer: (body: Record<string, unknown>) => unknown;
let turns: unknown[];
const onFired = vi.fn();

async function mount(items: TranscriptItem[] = [user, tool, error], live = true) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => {
    root!.render(<UsageLimitServerDock target="srv" limit={findActiveUsageLimit(items)!} brand="claude" live={live}
      observedAt={START} canSend onResume={vi.fn()} onFired={onFired} />);
  });
  await flush();
}
const flush = () => act(async () => { await vi.advanceTimersByTimeAsync(0); });
const text = () => container.textContent ?? "";
const switches = () => [...container.querySelectorAll<HTMLButtonElement>("button[role=switch]")];
const mainSwitch = () => container.querySelector<HTMLButtonElement>('button[aria-label="Limit yenilenince otomatik devam et"]');
const permissionSwitch = () => container.querySelector<HTMLButtonElement>('button[aria-label="Kimse yokken devam etmesine izin ver"]');

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers({ now: START });
  localStorage.clear();
  reloadResumeIntents();
  resetAccountLabelsForTests([{ id: "acc-1", brand: "claude", active: true, provider_quota_known: false }]);
  writeAutoResumeEnabled(true);
  list = [wire()]; puts = []; turns = []; onFired.mockReset();
  putAnswer = (body) => wire({ status: body.enabled ? "armed" : "cancelled", reason: body.enabled ? undefined : "cancelled",
    unattended: body.unattended ?? false, revision: 2 });
  mocks.json.mockReset();
  mocks.json.mockImplementation(async (_service: string, method: string, path: string, body: unknown, _t: unknown, _i: unknown, target: string) => {
    expect(target).toBe("srv");
    if (method === "GET" && path === "/v1/chat/resumes") { if (list instanceof Error) throw list; return list; }
    if (method === "PUT") { puts.push({ path, body }); return putAnswer(body as Record<string, unknown>); }
    if (method === "GET" && path === "/v1/chat/turns") return turns;
    throw new Error(`unexpected ${method} ${path}`);
  });
});
afterEach(async () => {
  await act(async () => { root?.unmount(); });
  root = undefined; document.body.innerHTML = "";
  expect(vi.getTimerCount()).toBe(0);
  vi.useRealTimers();
});

it("armed: from the gateway's intent, matched by the limit's turn id; the app keeps no intent of its own", async () => {
  await mount();
  expect(text()).toContain("'de sunucu otomatik devam ettirecek");
  expect(text()).toContain("Uygulama kapalı olsa da sunucu devam ettirir");
  expect(text()).toContain("Mesaj gönderirsen ya da anahtarı kapatırsan iptal olur");
  expect(mainSwitch()!.getAttribute("aria-checked")).toBe("true");
  expect(listResumeIntents()).toHaveLength(0);
});

it("turning it off sends PUT enabled:false with the revision", async () => {
  await mount();
  await act(async () => mainSwitch()!.click());
  await flush();
  expect(puts).toEqual([{ path: `/v1/chat/resumes/${LIMIT}`, body: { enabled: false, revision: 1 } }]);
  expect(mainSwitch()!.getAttribute("aria-checked")).toBe("false");
  expect(text()).toContain("Otomatik devam kapalı");
});

it("kept off (not requested): can be turned on", async () => {
  list = [wire({ status: "cancelled", reason: "not_requested" })];
  await mount();
  expect(mainSwitch()!.getAttribute("aria-checked")).toBe("false");
  await act(async () => mainSwitch()!.click());
  await flush();
  expect(puts[0]!.body).toEqual({ enabled: true, revision: 1 });
  expect(mainSwitch()!.getAttribute("aria-checked")).toBe("true");
});

it("blocked in an approval-free chat: the permission is given with PUT {enabled, unattended}, and can be taken back", async () => {
  list = [wire({ status: "blocked", reason: "unattended_required", asks_approval: false })];
  await mount();
  expect(text()).toContain("kimse yokken devam etmesi için bu sohbete ayrıca izin ver");
  expect(mainSwitch()).toBeNull();
  await act(async () => permissionSwitch()!.click());
  await flush();
  expect(puts[0]!.body).toEqual({ enabled: true, unattended: true, revision: 1 });
  putAnswer = (body) => wire({ status: "armed", asks_approval: false, unattended: body.unattended, revision: 3 });
  list = [wire({ status: "armed", asks_approval: false, unattended: true, revision: 2 })];
  await act(async () => { window.dispatchEvent(new Event("focus")); });
  await flush();
  expect(permissionSwitch()!.getAttribute("aria-checked")).toBe("true");
  await act(async () => permissionSwitch()!.click());
  await flush();
  expect(puts[1]!.body).toEqual({ enabled: true, unattended: false, revision: 2 });
});

it("a revision conflict refreshes the card from the answer, without an error", async () => {
  await mount();
  putAnswer = () => { throw new ApiError(409, JSON.stringify({ code: "revision_mismatch", error: "x",
    resume: wire({ status: "cancelled", reason: "cancelled", revision: 5 }) })); };
  await act(async () => mainSwitch()!.click());
  await flush();
  expect(mainSwitch()!.getAttribute("aria-checked")).toBe("false");
  expect(text()).not.toContain("değiştirilemedi");
  expect(text()).not.toContain("revision");
});

it("a refused change says why in plain words, never the code", async () => {
  list = [wire({ status: "cancelled", reason: "not_requested" })];
  putAnswer = () => { throw new ApiError(409, JSON.stringify({ code: "resume_obsolete", error: "x",
    resume: wire({ status: "cancelled", reason: "new_turn_started", revision: 2 }) })); };
  await mount();
  await act(async () => mainSwitch()!.click());
  await flush();
  expect(text()).toContain("Sohbete bu limitten sonra yeni mesaj yazıldı");
  expect(text()).not.toContain("resume_obsolete");
  expect(mainSwitch()).toBeNull();
});

it("unreachable: the last known state stays, with a note, and the switch is passive", async () => {
  await mount();
  list = new ApiError(0, "offline");
  await act(async () => { window.dispatchEvent(new Event("focus")); });
  await flush();
  expect(text()).toContain("'de sunucu otomatik devam ettirecek");
  expect(text()).toContain("Sunucuya ulaşılamadı");
  expect(mainSwitch()!.disabled).toBe(true);
});

it("no intent for this limit: the reset time is not certain, retry by hand", async () => {
  list = [];
  await mount([user, tool, error], false);
  expect(text()).toContain("Sıfırlanma saati kesin değil; sunucu otomatik devam kurmadı, elle yeniden dene");
  expect(switches()).toHaveLength(0);
});

it("a limit with no turn id is matched to nothing (no guess)", async () => {
  await mount([user, { ...error, id: "e-old" }], false);
  expect(text()).toContain("elle yeniden dene");
  expect(mocks.json).not.toHaveBeenCalled();
});

it("fired: says so and brings the gateway's turn in; waiting on an approval says that", async () => {
  list = [wire({ status: "fired", fired_turn_id: FIRED })];
  turns = [{ turn_id: FIRED, state: "running", awaiting_approval: { count: 1, kinds: ["Bash"] } }];
  await mount();
  expect(onFired).toHaveBeenCalledWith(FIRED);
  expect(text()).toContain("Sunucu devam ettirdi; devam turu onay bekliyor");
  // Still up a little later (the recovery did not land): asked again, a bounded number of times.
  await act(async () => { await vi.advanceTimersByTimeAsync(10_000); });
  expect(onFired).toHaveBeenCalledTimes(3);
});

it("fired and limited again: says the resume hit the limit too", async () => {
  list = [wire({ status: "fired", fired_turn_id: FIRED, reason: "resume_hit_limit" })];
  await mount();
  expect(text()).toContain("devam da limite takıldı");
});

it("the resumed turn's own limit: its card comes off, no switch, nothing kept by the app", async () => {
  const resumed: TranscriptItem[] = [user, tool, error,
    { id: `resume:${LIMIT}`, kind: "user", text: "devam", input: { auto_resume: "continue" } },
    { id: `turn:${FIRED}:1`, kind: "text", text: "kısmen" },
    { id: `turn:${FIRED}:2`, kind: "error", text: "limit", code: "usage_limit", errorClass: "rate_limited",
      retryAt: "2026-12-01T16:00:00Z", retrySource: "provider" }];
  list = [wire({ status: "fired", fired_turn_id: FIRED, reason: "resume_hit_limit" })];
  await mount(resumed);
  expect(findActiveUsageLimit(resumed)!.followUp).toBe(true);
  expect(text()).toContain("Otomatik devam yine limite takıldı; bu kartta otomatik devam kapalı geldi");
  expect(switches()).toHaveLength(0);
  expect(listResumeIntents()).toHaveLength(0);
});

it("unmounting (another chat) leaves no timer behind", async () => {
  list = [wire({ fire_at: "2026-12-01T10:00:30Z" })];
  await mount();
  expect(vi.getTimerCount()).toBeGreaterThan(0);
  await act(async () => { root!.unmount(); });
  root = undefined;
  expect(vi.getTimerCount()).toBe(0);
});
