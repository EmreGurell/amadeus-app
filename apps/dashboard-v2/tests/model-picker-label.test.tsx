import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ModelPicker, targetChipLabel, useModelPickerCatalog, useSelectedModelCatalog, type ChatTarget, type ModelPickerCatalog } from "@/components/app/model-picker";
import type { ModelCatalogResponse } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));

vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: vi.fn(async () => () => {}),
  ApiError: class ApiError extends Error {},
}));

vi.mock("@/components/app/settings-accounts", () => ({
  ProviderLogo: ({ provider }: { provider: { label: string } }) => <span>{provider.label}</span>,
}));

vi.mock("@/components/app/agent-avatar", () => ({
  AgentAvatar: () => <span>agent</span>,
}));

vi.mock("@/components/ui/dropdown-menu", () => ({
  DropdownMenu: ({ children }: { children: ReactNode }) => <>{children}</>,
  DropdownMenuContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  DropdownMenuItem: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  DropdownMenuSeparator: () => null,
  DropdownMenuSub: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  DropdownMenuSubContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  DropdownMenuSubTrigger: ({ children }: { children: ReactNode }) => <button>{children}</button>,
  DropdownMenuTrigger: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

const target: ChatTarget = { kind: "brand", brand: "codex", accountId: "model-label-account", model: "gpt-6.1-sol" };
const providers = [{ id: "codex", label: "Codex", unit: "", kind: "cloud_cli" as const, logo_id: "openai" }];
const accounts = [{
  id: "model-label-account", brand: "codex", model: null, active: true, in_cooldown: false, cooldown_until: null,
}];
const catalog: ModelPickerCatalog = { providers, accounts, loaded: true, accountsLoaded: true, refresh: async () => {} };

function LabelHarness({
  selectedTarget = target,
  selectedProviders = providers,
  selectedAccounts = accounts,
}: {
  selectedTarget?: ChatTarget;
  selectedProviders?: ModelPickerCatalog["providers"];
  selectedAccounts?: ModelPickerCatalog["accounts"];
}) {
  const catalog: ModelPickerCatalog = { providers: selectedProviders, accounts: selectedAccounts, loaded: true, accountsLoaded: true, refresh: async () => {} };
  useSelectedModelCatalog(selectedTarget, selectedAccounts);
  return <>
    <ModelPicker agents={[]} catalog={catalog} value={selectedTarget} disabled={false} onChange={() => {}} />
    <span data-testid="assistant-label">{targetChipLabel(selectedTarget, selectedProviders, selectedAccounts)}</span>
  </>;
}

function CatalogStatusHarness() {
  const catalog = useModelPickerCatalog();
  return <output data-testid="catalog-status">{`${catalog.loaded}:${catalog.accountsLoaded}`}</output>;
}

describe("selected model label catalog", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    mocks.apiJson.mockReset();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    vi.restoreAllMocks();
  });

  it("loads the selected brand account catalog while closed and refreshes both labels once", async () => {
    const response: ModelCatalogResponse = {
      account_id: "model-label-account",
      models: [{ id: "gpt-6.1-sol", label: "GPT-6.1-Sol", fast_supported: false }],
    };
    let resolveCatalog!: (value: ModelCatalogResponse) => void;
    mocks.apiJson.mockReturnValue(new Promise<ModelCatalogResponse>((resolve) => { resolveCatalog = resolve; }));

    act(() => root?.render(<LabelHarness />));

    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
    expect(container.querySelector("button")?.textContent).toContain("GPT-6.1 Sol"); // read from the id until the list names it
    expect(container.textContent).not.toContain("gpt-6.1-sol");
    expect(container.textContent).not.toContain("Modeller");

    act(() => root?.render(<LabelHarness />));
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);

    await act(async () => {
      resolveCatalog(response);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.querySelector('[data-testid="assistant-label"]')?.textContent).toBe("GPT-6.1-Sol");
    expect(container.querySelector("button")?.textContent).toContain("GPT-6.1-Sol");
    expect(container.textContent).not.toContain("Modeller");

    act(() => root?.render(<LabelHarness />));
    expect(mocks.apiJson).toHaveBeenCalledTimes(1);
  });

  it("keeps provider readiness when the account request fails", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.apiJson.mockImplementation((_service: string, _method: string, path: string) => {
      if (path === "/accounts/providers") return Promise.resolve({ providers });
      return Promise.reject(new Error("accounts unavailable"));
    });

    await act(async () => {
      root?.render(<CatalogStatusHarness />);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.querySelector('[data-testid="catalog-status"]')?.textContent).toBe("true:false");
  });

  it("resolves a legacy brand target without accountId through the active account and labels from its catalog", async () => {
    const selectedTarget: ChatTarget = { kind: "brand", brand: "claude", model: "stored-model-id" };
    const selectedProviders: ModelPickerCatalog["providers"] = [
      { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
    ];
    const selectedAccounts: ModelPickerCatalog["accounts"] = [{
      id: "active-claude-account", brand: "claude", model: null, active: true, in_cooldown: false, cooldown_until: null,
    }];
    const response: ModelCatalogResponse = {
      account_id: "active-claude-account",
      models: [{ id: "stored-model-id", label: "Catalog model label", fast_supported: false }],
    };
    let resolveCatalog!: (value: ModelCatalogResponse) => void;
    mocks.apiJson.mockReturnValue(new Promise<ModelCatalogResponse>((resolve) => { resolveCatalog = resolve; }));

    act(() => root?.render(<LabelHarness
      selectedTarget={selectedTarget}
      selectedProviders={selectedProviders}
      selectedAccounts={selectedAccounts}
    />));

    expect(mocks.apiJson).toHaveBeenCalledWith(
      "gateway", "GET", "/v1/models?brand=claude&account_id=active-claude-account",
    );
    expect(container.querySelector('[data-testid="assistant-label"]')?.textContent).toBe("stored-model-id");

    await act(async () => {
      resolveCatalog(response);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.querySelector('[data-testid="assistant-label"]')?.textContent).toBe("Catalog model label");
    expect(container.querySelector("button")?.textContent).toContain("Catalog model label");
  });
});
