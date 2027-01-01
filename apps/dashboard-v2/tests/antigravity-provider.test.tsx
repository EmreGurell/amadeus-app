/** @vitest-environment jsdom */
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConfirmProvider } from "@/components/app/confirm-dialog";
import { ModelPickerPanel, reasoningEffortsForTarget, type ChatTarget } from "@/components/app/model-picker";
import { SettingsAccounts } from "@/components/app/settings-accounts";
import type { AccountStatus, Provider } from "@/lib/api";
import { compactDisabledReason } from "@/lib/context-usage";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), useAccounts: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson, onBackendReady: vi.fn(async () => () => {}) }));
vi.mock("@/hooks/use-accounts", () => ({ modelIsAdded: () => false, runningLoginEnv: () => null, useAccounts: mocks.useAccounts }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const provider: Provider = { id: "antigravity", label: "Antigravity", unit: "Hesap", kind: "cloud_cli", logo_id: "rocket", single_login: true };
const account = { id: "antigravity-1a2b", brand: "antigravity", active: true, in_cooldown: false, cooldown_until: null } as AccountStatus;

let root: Root, container: HTMLDivElement;
const button = (text: string) => Array.from(document.querySelectorAll("button")).find((item) => item.textContent?.trim() === text);

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  mocks.apiJson.mockReset().mockResolvedValue({ account_id: account.id, models: [
    { id: "gemini-helium", label: "Gemini Helium", reasoning_efforts: ["low", "high"], default_reasoning_effort: "high", fast_supported: false },
  ] });
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

describe("Antigravity", () => {
  it("shows the computer's one sign-in and no way to add a second account", async () => {
    mocks.useAccounts.mockReturnValue({
      providers: { kind: "ready", value: [provider] }, accounts: { kind: "ready", value: [account] },
      login: { kind: "idle" }, ollamaModels: { kind: "ready", value: [] },
    });
    await act(async () => root.render(<ConfirmProvider><SettingsAccounts /></ConfirmProvider>));
    await act(async () => button("Yönet")?.click());
    expect(container.textContent).toContain("Bu bilgisayardaki Antigravity girişi");
    expect(container.textContent).not.toContain(account.id);
    expect(button("Hesap ekle")).toBeUndefined();
  });

  it("offers to install the program when it is not on this computer, and shows the line", async () => {
    const command = "irm https://antigravity.google/cli/install.ps1 | iex";
    const copied: string[] = []; const startLogin = vi.fn(async () => {});
    vi.stubGlobal("navigator", { platform: "Win32", userAgent: "Windows", clipboard: { writeText: async (text: string) => { copied.push(text); } } });
    mocks.useAccounts.mockReturnValue({
      providers: { kind: "ready", value: [provider] }, accounts: { kind: "ready", value: [] },
      login: { kind: "error", brand: "antigravity", message: "start: not found", installCommand: command }, startLogin, ollamaModels: { kind: "ready", value: [] },
    });
    await act(async () => root.render(<ConfirmProvider><SettingsAccounts /></ConfirmProvider>));
    if (!container.textContent?.includes(command)) await act(async () => (button("Yönet") ?? button("Bağlan"))?.click());
    expect(container.textContent).toContain("Önce Antigravity programının kurulması gerekiyor");
    expect(container.textContent).not.toContain("start: not found");
    await act(async () => button("Kur")?.click());
    expect(startLogin).toHaveBeenCalledWith("antigravity", true);
    await act(async () => button("Kopyala")?.click());
    expect(copied).toEqual([command]);
    vi.unstubAllGlobals();
  });

  it("lists its models and their levels, without fast mode or compaction", async () => {
    const picked: ChatTarget[] = [];
    await act(async () => root.render(<ModelPickerPanel agents={[]} catalog={{ providers: [provider], accounts: [account] }}
      value={{ kind: "brand", brand: "antigravity" }} requireExplicitModel={false} searchRef={createRef<HTMLInputElement>()}
      onSelect={(target) => picked.push(target)} onOpenSettings={() => {}} onCatalogLoaded={() => {}} />));
    await act(async () => { await Promise.resolve(); });
    const option = Array.from(container.querySelectorAll<HTMLElement>("[role=option]")).find((item) => item.textContent?.includes("Gemini Helium"));
    await act(async () => option?.click());
    expect(picked[0]).toMatchObject({ kind: "brand", brand: "antigravity", model: "gemini-helium", accountId: account.id });
    expect(reasoningEffortsForTarget(picked[0], [account])).toEqual(["low", "high"]);
    expect(compactDisabledReason({ hasCliSession: true, brand: "antigravity", busy: false, queued: false, approvalWaiting: false, ready: true }))
      .toBe("Bu modelde sıkıştırma yok");
  });
});
