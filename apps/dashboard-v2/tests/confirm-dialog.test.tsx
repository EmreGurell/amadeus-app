/** @vitest-environment jsdom */
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConfirmDialog, ConfirmProvider, type ConfirmDialogProps, useConfirm } from "@/components/app/confirm-dialog";
import { CustomizeCard } from "@/components/app/customize/customize-card";
import { SettingsAccounts } from "@/components/app/settings-accounts";

const accountMocks = vi.hoisted(() => ({
  useAccounts: vi.fn(),
  removeAccount: vi.fn(),
  removeBrandAccounts: vi.fn(),
}));

vi.mock("@/hooks/use-accounts", () => ({
  modelIsAdded: (model: string, accounts: Array<{ brand: string; model?: string }>) => accounts.some((account) => account.brand === "ollama" && account.model === model),
  runningLoginEnv: () => null,
  useAccounts: accountMocks.useAccounts,
}));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

let root: Root | undefined;
let container: HTMLDivElement;

function mountDialog(overrides: Partial<ConfirmDialogProps> = {}) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  const props: ConfirmDialogProps = {
    open: true,
    onOpenChange: vi.fn(),
    title: "Delete item",
    description: "This action cannot be undone.",
    onConfirm: vi.fn(),
    ...overrides,
  };
  act(() => root?.render(<ConfirmDialog {...props} />));
}

function click(element: Element | null) {
  if (!element) throw new Error("Expected element was not rendered");
  act(() => element.dispatchEvent(new MouseEvent("click", { bubbles: true })));
}

function buttonWithText(text: string) {
  return Array.from(document.querySelectorAll("button"))
    .find((button) => button.textContent?.trim() === text) ?? null;
}

function menuItemWithText(text: string) {
  return Array.from(document.querySelectorAll('[role="menuitem"]'))
    .find((item) => item.textContent?.trim() === text) ?? null;
}

let confirmFromHook: ReturnType<typeof useConfirm> | undefined;

function ConfirmHookHarness() {
  confirmFromHook = useConfirm();
  return null;
}

function mountConfirmProvider() {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  act(() => root?.render(<ConfirmProvider><ConfirmHookHarness /></ConfirmProvider>));
}

function mount(children: ReactNode) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  act(() => root?.render(children));
}

function mockAccounts() {
  accountMocks.removeAccount.mockReset().mockResolvedValue(undefined);
  accountMocks.removeBrandAccounts.mockReset().mockResolvedValue(undefined);
  accountMocks.useAccounts.mockReturnValue({
    providers: { kind: "ready", value: [{ id: "openai", label: "OpenAI", kind: "cloud_cli", logo_id: "openai" }] },
    accounts: { kind: "ready", value: [{ id: "account-1", brand: "openai", active: true, in_cooldown: false }] },
    login: { kind: "idle" },
    ollamaModels: { kind: "ready", value: [] },
    startLogin: vi.fn(),
    cancelLogin: vi.fn(),
    retryFinalize: vi.fn(),
    dismissLogin: vi.fn(),
    addOllamaModel: vi.fn(),
    removeAccount: accountMocks.removeAccount,
    removeBrandAccounts: accountMocks.removeBrandAccounts,
    refreshProviders: vi.fn(),
    refreshAccounts: vi.fn(),
    refreshOllamaModels: vi.fn(),
  });
}

async function clickAndFlush(element: Element | null) {
  if (!element) throw new Error("Expected element was not rendered");
  await act(async () => {
    element.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    await Promise.resolve();
  });
}

function openMenu(element: Element | null) {
  if (!element) throw new Error("Expected menu trigger was not rendered");
  act(() => {
    element.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("pointerup", { bubbles: true, button: 0 }));
    element.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0 }));
  });
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  document.body.innerHTML = "";
  accountMocks.useAccounts.mockReset();
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
});

describe("ConfirmDialog", () => {
  it("renders its title and description with aria-describedby wiring", () => {
    mountDialog();

    const content = document.querySelector<HTMLElement>('[data-slot="dialog-content"]');
    const description = document.querySelector<HTMLElement>("[data-slot=dialog-description]");
    expect(document.body.textContent).toContain("Delete item");
    expect(description?.textContent).toBe("This action cannot be undone.");
    expect(content?.getAttribute("aria-describedby")).toBe(description?.id);
  });

  it("calls onConfirm when its confirm button is clicked", () => {
    const onConfirm = vi.fn();
    mountDialog({ confirmLabel: "Delete", onConfirm });

    click(buttonWithText("Delete"));

    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("blocks closing while busy and shows a spinner", () => {
    const onOpenChange = vi.fn();
    mountDialog({ busy: true, onOpenChange });

    const closeButton = document.querySelector<HTMLButtonElement>('button[aria-label="Kapat"]');
    const cancelButton = buttonWithText("Vazgeç") as HTMLButtonElement | null;
    const confirmButton = buttonWithText("Sil") as HTMLButtonElement | null;
    expect(closeButton?.disabled).toBe(true);
    expect(cancelButton?.disabled).toBe(true);
    expect(confirmButton?.disabled).toBe(true);
    expect(confirmButton?.querySelector('[data-slot="spinner"]')).not.toBeNull();

    const content = document.querySelector<HTMLElement>('[data-slot="dialog-content"]');
    const overlay = document.querySelector<HTMLElement>('[data-slot="dialog-overlay"]');
    act(() => {
      content?.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
      overlay?.dispatchEvent(new MouseEvent("pointerdown", { bubbles: true, button: 0 }));
    });

    expect(onOpenChange).not.toHaveBeenCalled();
  });

  it("keeps the footer clear of the clipped negative bottom margin", () => {
    mountDialog();

    const footer = document.querySelector<HTMLElement>('[data-slot="dialog-footer"]');
    expect(footer?.className).not.toContain("-mb-4");
    expect(footer?.className).toContain("-mb-0");
  });

  it("resolves true when a useConfirm prompt is accepted", async () => {
    mountConfirmProvider();
    let result!: Promise<boolean>;
    act(() => {
      result = confirmFromHook!({ title: "Confirm", description: "Continue?", confirmLabel: "Continue" });
    });

    click(buttonWithText("Continue"));

    await expect(result).resolves.toBe(true);
  });

  it("resolves false when a useConfirm prompt is cancelled", async () => {
    mountConfirmProvider();
    let result!: Promise<boolean>;
    act(() => {
      result = confirmFromHook!({ title: "Confirm", description: "Continue?" });
    });

    click(buttonWithText("Vazgeç"));

    await expect(result).resolves.toBe(false);
  });

  it("resolves the previous prompt false when a second prompt replaces it", async () => {
    mountConfirmProvider();
    let first!: Promise<boolean>;
    let second!: Promise<boolean>;
    act(() => {
      first = confirmFromHook!({ title: "First", description: "First prompt", confirmLabel: "Accept second" });
      second = confirmFromHook!({ title: "Second", description: "Second prompt", confirmLabel: "Accept second" });
    });

    await expect(first).resolves.toBe(false);
    expect(document.body.textContent).toContain("Second");
    click(buttonWithText("Accept second"));
    await expect(second).resolves.toBe(true);
  });

  it("resolves a pending prompt false when the provider unmounts", async () => {
    mountConfirmProvider();
    let result!: Promise<boolean>;
    act(() => {
      result = confirmFromHook!({ title: "Confirm", description: "Continue?" });
    });

    const mountedRoot = root;
    await act(async () => mountedRoot?.unmount());
    root = undefined;

    await expect(result).resolves.toBe(false);
  });

  it("throws a clear error when useConfirm is used without a provider", () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);

    expect(() => act(() => root?.render(<ConfirmHookHarness />)))
      .toThrow("useConfirm must be used within a ConfirmProvider");
  });

  it("opens a shared confirmation before deleting an account", async () => {
    mockAccounts();
    mount(<ConfirmProvider><SettingsAccounts /></ConfirmProvider>);

    click(buttonWithText("Yönet"));
    click(document.querySelector('[aria-label="account-1 hesabını sil"]'));
    expect(document.body.textContent).toContain("Hesabı sil");
    expect(document.body.textContent).toContain("account-1” hesabı silinsin mi?");

    await clickAndFlush(buttonWithText("Vazgeç"));
    expect(accountMocks.removeAccount).not.toHaveBeenCalled();

    click(document.querySelector('[aria-label="account-1 hesabını sil"]'));
    await clickAndFlush(buttonWithText("Sil"));
    expect(accountMocks.removeAccount).toHaveBeenCalledWith("account-1");
  });

  it("opens a shared confirmation before removing every account for a provider", async () => {
    mockAccounts();
    mount(<ConfirmProvider><SettingsAccounts /></ConfirmProvider>);

    openMenu(document.querySelector('[aria-label="OpenAI seçenekleri"]'));
    click(menuItemWithText("Tüm hesapları kaldır"));
    expect(document.body.textContent).toContain("Hesapları kaldır");
    expect(document.body.textContent).toContain("Tüm hesaplar kaldırılsın mı?");

    await clickAndFlush(buttonWithText("Kaldır"));
    expect(accountMocks.removeBrandAccounts).toHaveBeenCalledWith("openai");
  });

  it("keeps a removal dialog busy until the action completes", async () => {
    let finishRemoval!: () => void;
    const remove = vi.fn(() => new Promise<void>((resolve) => { finishRemoval = resolve; }));
    mount(<ConfirmProvider><CustomizeCard icon={null} title="Connector" subtitle="" onRemove={remove} /></ConfirmProvider>);

    openMenu(document.querySelector('[aria-label="Connector menüsü"]'));
    click(menuItemWithText("Sil"));
    expect(document.body.textContent).toContain("Kaldır");
    await clickAndFlush(buttonWithText("Sil"));

    const confirmButton = buttonWithText("Sil") as HTMLButtonElement | null;
    expect(remove).toHaveBeenCalledTimes(1);
    expect(confirmButton?.disabled).toBe(true);
    expect(confirmButton?.querySelector('[data-slot="spinner"]')).not.toBeNull();

    await act(async () => {
      finishRemoval();
      await Promise.resolve();
    });
    expect(document.body.textContent).not.toContain("“Connector” kaldırılsın mı?");
  });

  it("uses a shared confirmation dialog for disabling Gmail", async () => {
    const onToggle = vi.fn().mockResolvedValue(undefined);
    mount(<ConfirmProvider><CustomizeCard icon={null} title="Gmail" subtitle="" checked confirmToggleOff onToggle={onToggle} /></ConfirmProvider>);

    click(document.querySelector('[role="switch"]'));
    expect(document.body.textContent).toContain("Gmail bağlantısını kes");
    expect(document.body.textContent).toContain("Gmail bağlantısı kesilsin mi?");
    await clickAndFlush(buttonWithText("Bağlantıyı kes"));

    expect(onToggle).toHaveBeenCalledWith(false);
  });
});
