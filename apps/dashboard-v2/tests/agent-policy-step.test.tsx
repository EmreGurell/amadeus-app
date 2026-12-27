import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AgentPolicyStep } from "@/components/app/customize/agent-policy-step";
import { agentFormFrom, type AgentForm } from "@/components/app/customize/agent-dialog-types";

const mocks = vi.hoisted(() => ({
  apiJson: vi.fn(),
  onBackendReady: vi.fn(async () => () => {}),
  onGatewayReady: vi.fn(async () => () => {}),
}));

vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: mocks.onBackendReady,
  onGatewayReady: mocks.onGatewayReady,
}));

function PolicyHarness({ scopes }: { scopes: string[] }) {
  const [form, setForm] = useState<AgentForm>(() => ({ ...agentFormFrom(), memoryReadScopes: scopes }));
  return <AgentPolicyStep agents={[]} form={form} onChange={setForm} />;
}

describe("agent policy vault scopes", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    mocks.apiJson.mockReset();
    mocks.onBackendReady.mockClear();
    mocks.onGatewayReady.mockClear();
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

  it("loads live vault folders and lets an unavailable saved scope be removed", async () => {
    let resolveScopes!: (value: { scopes: string[] }) => void;
    mocks.apiJson.mockReturnValueOnce(new Promise((resolve) => { resolveScopes = resolve; }));

    await act(async () => {
      root?.render(<PolicyHarness scopes={["Projects", "Archived"]} />);
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "GET", "/v1/vault/scopes");
    expect(container.querySelector('[data-slot="spinner"]')).not.toBeNull();
    expect(container.textContent).toContain("Hiçbiri seçili değilse bütün notlar okunur");

    await act(async () => {
      resolveScopes({ scopes: ["Projects", "Daily"] });
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(container.querySelector('[data-slot="spinner"]')).toBeNull();
    const archived = [...container.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')]
      .find((checkbox) => checkbox.closest("label")?.textContent?.includes("Archived"));
    expect(archived).toBeDefined();
    expect(archived?.checked).toBe(true);
    expect(archived?.closest("label")?.textContent).toContain("not klasöründe yok");

    act(() => archived?.click());

    expect(archived?.checked).toBe(false);
  });

  it("shows a short error and keeps saved scopes editable when loading fails", async () => {
    mocks.apiJson.mockRejectedValueOnce(new Error("gateway unavailable"));

    await act(async () => {
      root?.render(<PolicyHarness scopes={["Archived"]} />);
      await new Promise((resolve) => setTimeout(resolve, 0));
    });

    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Not klasörleri yüklenemedi.");
    const archived = container.querySelector<HTMLInputElement>('input[type="checkbox"]');
    expect(archived?.checked).toBe(true);
    expect(archived?.closest("label")?.textContent).not.toContain("not klasöründe yok");
  });
});
