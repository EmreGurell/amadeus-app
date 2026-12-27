/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { FULL_AUTO_WARNING, UsageLimitDock, fullWindowReset } from "@/components/app/usage-limit-dock";
import { findActiveUsageLimit, writeAutoResumeEnabled } from "@/lib/usage-limit";
import { getResumeIntent, reloadResumeIntents, runResumeClock, scheduleResume } from "@/lib/usage-limit-resume";
import type { TranscriptItem } from "@/lib/transcript";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";
import type { AccountsUsage, ProviderUsageAccount, UsageWindow } from "@/lib/provider-usage";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;
const START = new Date("2026-10-27T10:00:00Z");
const RESET = "2026-10-27T11:00:00Z";
const user: TranscriptItem = { id: "u1", kind: "user", text: "devam et" };
// The limited account's id is shaped like an email address: the card names it only by its label.
const ID = "limit.person@example.com";
const LABELS = [
  { id: "first.person@example.com", brand: "claude", active: true, provider_quota_known: false },
  { id: ID, brand: "claude", active: true, provider_quota_known: false },
];
const structured = (fields: Partial<TranscriptItem> = {}): TranscriptItem => ({ id: "e1", kind: "error", text: "limit", code: "usage_limit",
  errorClass: "rate_limited", retryAt: RESET, retrySource: "provider", limitWindow: "five_hour", brand: "claude", account: ID,
  hasFallback: false, ...fields });
const active = (items: TranscriptItem[]) => findActiveUsageLimit(items)!;

type Props = Partial<Parameters<typeof UsageLimitDock>[0]>;
function dock(props: Props = {}) {
  return <UsageLimitDock chatKey="session:1" limit={active([user, structured()])} brand="claude" live observedAt={START}
    canSend onResume={vi.fn()} {...props} />;
}
async function mount(props: Props = {}) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  await act(async () => { root!.render(dock(props)); });
}
async function rerender(props: Props = {}) { await act(async () => { root!.render(dock(props)); }); }
const text = () => container.textContent ?? "";
const toggle = () => container.querySelector<HTMLButtonElement>("button[role=switch]");

describe("usage limit card from the structured error", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers({ now: START });
    window.localStorage.clear();
    reloadResumeIntents();
    resetAccountLabelsForTests(LABELS);
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined; document.body.innerHTML = ""; vi.useRealTimers();
  });

  it("shows account, kind, exact reset and fallback, and schedules the card's intent", async () => {
    await mount();
    expect(text()).toContain("Claude kullanım limiti doldu");
    expect(text()).toContain("5 saatlik oturum limiti · Hesap: Claude hesabı 2");
    expect(text()).not.toContain(ID);
    expect(text()).toContain("Yenilenme: yaklaşık 1 saat sonra");
    expect(text()).not.toContain("Tahmini");
    expect(text()).toContain("Bütün uygun hesaplar limitte.");
    expect(text()).toContain("'de otomatik devam edecek");
    expect(getResumeIntent("session:1", "e1")).toMatchObject({ status: "scheduled", source: "provider", kind: "resend", account: ID });
    expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  });

  it("says this chat is bound to the account when another one exists", async () => {
    await mount({ limit: active([user, structured({ hasFallback: true })]) });
    expect(text()).toContain("Bu sohbet bu hesaba bağlı; başka uygun hesap var.");
    expect(text()).not.toContain("Bütün");
  });

  it("offers no automatic resume for an estimated or unknown reset, only a retry", async () => {
    const onResume = vi.fn();
    await mount({ onResume, limit: active([user, structured({ retrySource: "estimate" })]) });
    expect(text()).toContain("Tahmini yenilenme");
    expect(text()).toContain("otomatik devam yalnız kesin saatte çalışır");
    expect(toggle()).toBeNull();
    expect(getResumeIntent("session:1", "e1")).toBeUndefined();
    await act(async () => { root!.unmount(); });
    await mount({ onResume, limit: active([user, structured({ retryAt: undefined, retrySource: undefined })]) });
    expect(text()).toContain("Sıfırlanma saati bilinmiyor, elle yeniden dene");
    expect(toggle()).toBeNull();
    const retry = [...container.querySelectorAll("button")].find((button) => button.textContent === "Yeniden dene")!;
    await act(async () => { retry.click(); });
    expect(onResume).toHaveBeenCalledWith("resend", true);
  });

  it("uses the usage service's full window when the error has no trusted time", async () => {
    const probeUsage = vi.fn(async () => ({ date: "", accounts: [{ id: ID, brand: "claude", active: true, provider_quota_known: true,
      quota_updated_at: START.toISOString(), stale: false, windows: [{ kind: "five_hour" as const, percent_used: 100, resets_at: RESET }, { kind: "weekly" as const, percent_used: 40, resets_at: "2026-10-30T00:00:00Z" }] }] }));
    await mount({ probeUsage, limit: active([user, structured({ retryAt: undefined, retrySource: undefined, limitWindow: undefined })]) });
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(probeUsage).toHaveBeenCalledTimes(1);
    expect(getResumeIntent("session:1", "e1")).toMatchObject({ status: "scheduled", source: "usage_window" });
    expect(text()).toContain("5 saatlik oturum limiti");
  });

  it("a turn that ran tools resumes with a short continue message, not the same message", async () => {
    await mount({ limit: active([user, { id: "b", kind: "tool", tool: "Bash", completed: true }, structured()]) });
    expect(getResumeIntent("session:1", "e1")?.kind).toBe("continue");
    expect(text()).toContain("kısa bir devam mesajıyla");
  });

  it("switching it off cancels for good; the general preference only decides how it starts", async () => {
    await mount();
    await act(async () => { toggle()!.click(); });
    expect(getResumeIntent("session:1", "e1")?.status).toBe("cancelled");
    await act(async () => { root!.unmount(); });
    reloadResumeIntents();
    await mount();
    expect(getResumeIntent("session:1", "e1")?.status).toBe("cancelled");
    expect(text()).toContain("Otomatik devam iptal edildi");
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    await act(async () => { root!.unmount(); });
    window.localStorage.clear(); reloadResumeIntents();
    writeAutoResumeEnabled(false);
    await mount();
    expect(getResumeIntent("session:1", "e1")).toBeUndefined();
    expect(toggle()?.getAttribute("aria-checked")).toBe("false");
    await act(async () => { toggle()!.click(); });
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
  });

  it("starts off on a card whose turn was itself an automatic resume, and for a limit read from history", async () => {
    const resumed: TranscriptItem = { id: "u2", kind: "user", text: "devam", input: { auto_resume: "continue" } };
    await mount({ limit: active([user, structured({ id: "e0" }), resumed, structured()]) });
    expect(getResumeIntent("session:1", "e1")).toBeUndefined();
    expect(text()).toContain("yine limite takıldı");
    await act(async () => { root!.unmount(); });
    await mount({ live: false });
    expect(getResumeIntent("session:1", "e1")).toBeUndefined();
  });

  it("shows the state of an intent: due, sent, failed with its reason, and asks when woken late", async () => {
    scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: Date.parse(RESET), source: "provider", kind: "resend" }, START.getTime());
    await mount();
    runResumeClock(Date.parse(RESET) + 20_000);
    await rerender();
    expect(text()).toContain("Otomatik devam bekleniyor");
    window.localStorage.clear(); reloadResumeIntents();
    scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: Date.parse(RESET), source: "provider", kind: "resend" }, START.getTime());
    runResumeClock(Date.parse(RESET) + 2 * 3_600_000);
    const onResume = vi.fn();
    await rerender({ onResume });
    expect(text()).toContain("Limit sıfırlandı. Şimdi devam et?");
    const now = [...container.querySelectorAll("button")].find((button) => button.textContent === "Şimdi devam et")!;
    await act(async () => { now.click(); });
    expect(onResume).toHaveBeenCalledWith("resend", true);
  });

  it("warns plainly in the approval-free mode", async () => {
    await mount({ fullAuto: true });
    expect(text()).toContain(FULL_AUTO_WARNING);
    await act(async () => { root!.unmount(); });
    await mount();
    expect(text()).not.toContain(FULL_AUTO_WARNING);
  });

  it("draws no limit card for payment or auth failures", () => {
    expect(findActiveUsageLimit([user, structured({ code: undefined, errorClass: "payment_required" })])).toBeNull();
    expect(findActiveUsageLimit([user, structured({ code: undefined, errorClass: "auth" })])).toBeNull();
  });

  it("names no account on the card for an id the account list does not hold", async () => {
    await mount({ limit: active([user, structured({ account: "gone@example.com" })]) });
    expect(container.querySelector("[data-usage-limit-meta]")?.textContent).toBe("5 saatlik oturum limiti");
    expect(text()).not.toContain("gone@example.com");
  });

  it("finds the full window only for the limited account", () => {
    const usage = { date: "", accounts: [
      { id: "a", brand: "claude", active: true, provider_quota_known: true, stale: false, windows: [{ kind: "weekly" as const, percent_used: 100, resets_at: RESET }] },
      { id: "b", brand: "claude", active: true, provider_quota_known: true, stale: false, windows: [] },
    ] };
    expect(fullWindowReset(usage, { brand: "claude" }, START, START)).toBeNull();
    expect(fullWindowReset(usage, { account: "a" }, START, START)).toMatchObject({ window: "weekly" });
    expect(fullWindowReset(usage, { account: "a" }, new Date("2026-10-28T00:00:00Z"), START)).toBeNull();
    expect(fullWindowReset(usage, { account: "missing" }, START, START)).toBeNull();
  });

  // Fix 1, item 1: a polled window is a reset time only when it is full, resets beyond the "too close" threshold, was
  // measured after the limit error and is the error's kind (else the account's full window that resets last).
  it("trusts a polled window only when it is full, ahead, fresh and the error's kind", () => {
    const ERROR_AT = new Date(START.getTime() - 5_000);
    const win = (fields: Partial<UsageWindow> = {}): UsageWindow => ({ kind: "five_hour", percent_used: 100, resets_at: RESET, ...fields });
    const usage = (windows: UsageWindow[], account: Partial<ProviderUsageAccount> = {}): AccountsUsage => ({ date: "", accounts: [
      { id: "a", brand: "claude", active: true, provider_quota_known: true, quota_updated_at: START.toISOString(), stale: false, windows, ...account }] });
    const of = (u: AccountsUsage, limitWindow?: string) => fullWindowReset(u, { account: "a", brand: "claude", limitWindow }, START, ERROR_AT);
    expect(of(usage([win()]), "five_hour")).toMatchObject({ window: "five_hour" });
    // Not full: the window kind alone is not enough (the review's case).
    expect(of(usage([win({ percent_used: 99 })]), "five_hour")).toBeNull();
    expect(of(usage([win({ percent_used: null })]), "five_hour")).toBeNull();
    // Past, or closer than the threshold.
    expect(of(usage([win({ resets_at: new Date(START.getTime() - 1).toISOString() })]), "five_hour")).toBeNull();
    expect(of(usage([win({ resets_at: new Date(START.getTime() + 20_000).toISOString() })]), "five_hour")).toBeNull();
    // Another kind than the error's.
    expect(of(usage([win({ kind: "weekly" })]), "five_hour")).toBeNull();
    // Unknown kind: the full window that resets last.
    const later = "2026-10-30T00:00:00Z";
    expect(of(usage([win(), win({ kind: "weekly", resets_at: later }), win({ kind: "weekly_model", percent_used: 50, resets_at: "2026-11-01T00:00:00Z" })])))
      .toMatchObject({ window: "weekly", resetsAt: new Date(later) });
    // Stale: measured before the error, flagged stale, or no way to tell.
    expect(of(usage([win()], { quota_updated_at: new Date(ERROR_AT.getTime() - 1).toISOString() }), "five_hour")).toBeNull();
    expect(of(usage([win()], { stale: true }), "five_hour")).toBeNull();
    expect(of(usage([win()], { quota_updated_at: "bozuk" }), "five_hour")).toBeNull();
    expect(of(usage([win()], { quota_updated_at: undefined, stale: undefined }), "five_hour")).toBeNull();
    expect(of(usage([win()], { quota_updated_at: undefined, stale: false }), "five_hour")).toMatchObject({ window: "five_hour" });
    // Another account's window, or another brand's.
    expect(fullWindowReset(usage([win()]), { account: "b", brand: "claude" }, START, ERROR_AT)).toBeNull();
    expect(fullWindowReset(usage([win()]), { account: "a", brand: "codex" }, START, ERROR_AT)).toBeNull();
  });

  it("keeps the reset unknown and schedules nothing when the polled window is not full", async () => {
    const probeUsage = vi.fn(async () => ({ date: "", accounts: [{ id: ID, brand: "claude", active: true, provider_quota_known: true,
      quota_updated_at: START.toISOString(), stale: false, windows: [{ kind: "five_hour" as const, percent_used: 80, resets_at: RESET }] }] }));
    await mount({ probeUsage, limit: active([user, structured({ id: "e7", retryAt: undefined, retrySource: undefined })]) });
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(probeUsage).toHaveBeenCalledTimes(1);
    expect(getResumeIntent("session:1", "e7")).toBeUndefined();
    expect(text()).toContain("Sıfırlanma saati bilinmiyor, elle yeniden dene");
  });
});
