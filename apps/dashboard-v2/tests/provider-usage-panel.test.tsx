import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { UsageRosterPanel } from "@/components/app/sidebar-footer/provider-usage";
import { fullestWindow, listedAccounts, type ProviderUsageAccount } from "@/lib/provider-usage";

vi.mock("@/components/app/settings-accounts", () => ({
  ProviderLogo: () => <svg aria-hidden="true" />,
}));
const account = (overrides: Partial<ProviderUsageAccount> = {}): ProviderUsageAccount => ({
  id: "fixture-a", brand: "claude", active: true, provider_quota_known: true,
  quota_state: "ok", stale: false, quota_updated_at: "2026-10-19T12:00:00Z",
  windows: [
    { kind: "five_hour", percent_used: 42, resets_at: "2026-10-20T12:00:00Z" },
    { kind: "weekly", percent_used: 73, resets_at: "2026-10-25T12:00:00Z" },
  ], ...overrides,
});

describe("usage limits panel", () => {
  let root: Root; let container: HTMLDivElement;
  beforeEach(() => {
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });
  const render = (accounts: ProviderUsageAccount[]) => act(async () => root.render(<UsageRosterPanel accounts={listedAccounts(accounts)} />));

  it("lists every account with its limits, never its identity", async () => {
    const privateId = ["synthetic", "example.invalid"].join("@");
    await render([account(), account({ id: privateId, active: false, windows: [{ kind: "weekly_model", percent_used: 19, resets_at: null, label: "Sonnet" }] })]);
    for (const text of ["%42", "%73", "%19", "Sonnet", "Claude hesabı 2", "Yedekte"]) expect(container.textContent?.includes(text)).toBe(true);
    expect(document.querySelector('time[datetime="2026-10-19T12:00:00Z"]')).not.toBeNull();
    // Boolean assertions keep even failure diagnostics free of the identity.
    expect(document.body.innerHTML.includes(privateId)).toBe(false);
  });

  it.each([["auth_expired", "yeniden giriş gerekiyor"], ["unavailable", "Kullanım şu anda alınamıyor"]] as const)("shows safe Turkish copy for %s and keeps stale limits", async (state, copy) => {
    await render([account({ quota_state: state, stale: true })]);
    for (const text of [copy, "Eski veri", "%42"]) expect(container.textContent?.includes(text)).toBe(true);
  });

  it("keeps a missing percentage unknown instead of zero", async () => {
    await render([account({ windows: [{ kind: "five_hour", percent_used: null, resets_at: null }] })]);
    expect(container.textContent?.includes("bilinmiyor")).toBe(true);
    expect(container.textContent?.includes("%0")).toBe(false);
    expect(container.querySelector('[role="meter"]')?.hasAttribute("aria-valuenow")).toBe(false);
  });

  it("leaves out Ollama and accounts without a limit, and says when none is left", async () => {
    await render([account({ id: "fixture-local", brand: "ollama" }), account({ id: "fixture-key", brand: "codex", quota_state: "unsupported" })]);
    expect(container.textContent).toBe("Kayıtlı hesap yok.");
  });

  it("finds the active account's fullest limit; passive and stale accounts do not count", () => {
    const accounts = [account(), account({ id: "b", active: false, windows: [{ kind: "weekly", percent_used: 99, resets_at: null }] }),
      account({ id: "c", stale: true, windows: [{ kind: "weekly", percent_used: 97, resets_at: null }] })];
    expect(fullestWindow(accounts)).toMatchObject({ used: 73, window: { kind: "weekly" }, account: { id: "fixture-a" } });
    expect(fullestWindow([])).toBeNull();
  });
});
