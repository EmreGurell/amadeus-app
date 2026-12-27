import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import {
  agentTarget, fetchModelCatalog, forgetModelCatalog, ModelPicker, nativeAgentEfforts, readStoredTarget, persistStoredTarget,
  reasoningEffortsForTarget, storedTarget, targetChipLabel, usableAgentEffort, type ChatTarget, type ModelPickerCatalog,
} from "@/components/app/model-picker";
import type { AccountStatus, Agent, ModelCatalogResponse, Provider } from "@/lib/api";

// H3.6d: a native agent's main chat takes an effort its model's own list states.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  onBackendReady: vi.fn(async () => () => {}),
  ApiError: class ApiError extends Error {},
}));
vi.mock("@/components/app/settings-accounts", () => ({
  ProviderLogo: ({ provider }: { provider: { label: string } }) => <span>{provider.label}</span>,
}));
vi.mock("@/components/app/agent-avatar", () => ({ AgentAvatar: () => <span /> }));
vi.mock("@/components/ui/dropdown-menu", () => ({
  DropdownMenu: ({ children }: { children: ReactNode }) => <>{children}</>,
  DropdownMenuContent: ({ children }: { children: ReactNode }) => <div data-menu="">{children}</div>,
  DropdownMenuTrigger: ({ children }: { children: ReactNode }) => <>{children}</>,
}));

const providers = [
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
  { id: "deepseek", label: "DeepSeek", unit: "", kind: "api", logo_id: "deepseek" },
  { id: "lmstudio", label: "LM Studio", unit: "", kind: "api", logo_id: "lmstudio" },
] as Provider[];
const account = (id: string, brand: string, model: string | null): AccountStatus =>
  ({ id, brand, model, active: true, in_cooldown: false, cooldown_until: null });
const accounts = [account("ds-1", "deepseek", "ds-flash"), account("ds-2", "deepseek", "ds-pro"),
  account("lm-1", "lmstudio", "qwen"), account("cl-1", "claude", null)];
const agent = (id: string, brand: string, fields: Partial<Agent> = {}) =>
  ({ id, name: id.toUpperCase(), brand, engine: "native", disabled: false, ...fields }) as Agent;
const ds = agent("ds", "deepseek");
const dsPinned = agent("ds-pinned", "deepseek", { account_id: "ds-2" });
const dsOwnModel = agent("ds-own", "deepseek", { model: "ds-plain" });
const lm = agent("lm", "lmstudio");
const claude = agent("cl", "claude");
const catalog: ModelPickerCatalog = { providers, accounts, loaded: true, accountsLoaded: true, refresh: async () => {} };

const lists: Record<string, ModelCatalogResponse> = {
  "ds-1": { account_id: "ds-1", models: [
    { id: "ds-flash", label: "DS Flash", reasoning_efforts: ["low", "high"], default_reasoning_effort: "high", fast_supported: false },
    { id: "ds-plain", label: "DS Plain", fast_supported: false },
  ] },
  "ds-2": { account_id: "ds-2", models: [{ id: "ds-pro", label: "DS Pro", reasoning_efforts: ["max"], fast_supported: false }] },
  // The gateway lists no efforts for a preset without a place for one.
  "lm-1": { account_id: "lm-1", models: [{ id: "qwen", label: "qwen", fast_supported: false }] },
  "cl-1": { account_id: "cl-1", models: [{ id: "default", label: "Varsayılan", reasoning_efforts: ["low", "high"], fast_supported: true }] },
} as unknown as Record<string, ModelCatalogResponse>;

let root: Root, host: HTMLDivElement;
beforeEach(async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  // The effort slider measures itself.
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, _method: string, path: string) => {
    const id = new URLSearchParams(path.split("?")[1]).get("account_id") ?? "";
    if (!lists[id]) throw new Error(`Unexpected ${path}`);
    return lists[id];
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  for (const [id, brand] of [["ds-1", "deepseek"], ["ds-2", "deepseek"], ["lm-1", "lmstudio"], ["cl-1", "claude"]]) forgetModelCatalog(brand, id);
  window.localStorage.clear();
});
const load = async (...ids: string[]) => {
  for (const id of ids) await fetchModelCatalog(accounts.find((a) => a.id === id)!.brand, id);
};

it("offers only the agent's model's own levels, and none before its list is known", async () => {
  expect(nativeAgentEfforts(ds, accounts, providers)).toBeNull();
  await load("ds-1", "ds-2", "lm-1");
  expect(nativeAgentEfforts(ds, accounts, providers)).toEqual(["low", "high"]);
  // The agent's pinned account, and its own model over the account's: as the gateway resolves them.
  expect(nativeAgentEfforts(dsPinned, accounts, providers)).toEqual(["max"]);
  expect(nativeAgentEfforts(dsOwnModel, accounts, providers)).toEqual([]);
  expect(nativeAgentEfforts(lm, accounts, providers)).toEqual([]);
  // A bridge agent takes none, whatever its catalog says.
  expect(nativeAgentEfforts(claude, accounts, providers)).toEqual([]);
  expect(reasoningEffortsForTarget(agentTarget(ds), accounts, providers)).toEqual(["low", "high"]);
  expect(reasoningEffortsForTarget(agentTarget(lm), accounts, providers)).toEqual([]);
});

it("drops a saved effort the model no longer lists, and keeps one while the list is unknown", async () => {
  expect(usableAgentEffort(ds, "xhigh", accounts, providers)).toBe("xhigh");
  await load("ds-1");
  expect(usableAgentEffort(ds, "high", accounts, providers)).toBe("high");
  expect(usableAgentEffort(ds, "xhigh", accounts, providers)).toBeUndefined();
  expect(usableAgentEffort(dsOwnModel, "high", accounts, providers)).toBeUndefined();
  expect(usableAgentEffort(ds, null, accounts, providers)).toBeUndefined();
});

it("keeps the agent's effort in the stored target and the chip", async () => {
  persistStoredTarget(storedTarget(agentTarget(ds, "high")));
  expect(readStoredTarget()).toEqual({ kind: "agent", agentId: "ds", effort: "high" });
  persistStoredTarget(storedTarget(agentTarget(ds)));
  expect(readStoredTarget()).toEqual({ kind: "agent", agentId: "ds" });
  expect(targetChipLabel(agentTarget(ds, "high"), providers, accounts)).toBe("DS · High");
  expect(targetChipLabel(agentTarget(ds), providers, accounts)).toBe("DS");
});

function Harness({ value, disabled = false, onChange, request = 0, agents = [ds, lm] }: {
  value: ChatTarget; disabled?: boolean; onChange: (target: ChatTarget) => void; request?: number; agents?: Agent[];
}) {
  return <ModelPicker agents={agents} catalog={catalog} value={value} disabled={disabled} onChange={onChange} openPickerRequest={request} />;
}

it("opens the effort card for a native agent with levels, without Fast; LM Studio's agent gets none", async () => {
  await load("ds-1", "lm-1");
  const changes: ChatTarget[] = [];
  let value: ChatTarget = agentTarget(lm);
  const render = (request: number) => act(async () => root.render(<Harness value={value} request={request}
    onChange={(target) => { changes.push(target); value = target; }} />));
  await render(0);
  await render(1);
  const option = (name: string) => Array.from(host.querySelectorAll<HTMLElement>("[role=option]")).find((row) => row.textContent?.includes(name))!;
  await act(async () => option("DS").click());
  expect(changes.at(-1)).toEqual(agentTarget(ds));
  await render(1);
  const slider = host.querySelector('[aria-label="Efor düzeyi"]');
  expect(slider).not.toBeNull();
  expect(host.textContent).toContain("Varsayılan (high)");
  expect(host.querySelector('[aria-label="Fast"]')).toBeNull();

  value = agentTarget(lm);
  await render(2);
  await act(async () => option("LM").click());
  await render(2);
  expect(host.querySelector('[aria-label="Efor düzeyi"]')).toBeNull();
});

it("replaces a stale effort with none, and changes nothing on a locked chat", async () => {
  await load("ds-1");
  const changes: ChatTarget[] = [];
  await act(async () => root.render(<Harness value={agentTarget(ds, "xhigh")} disabled onChange={(target) => changes.push(target)} />));
  expect(changes).toEqual([]);
  expect(host.querySelector("button")?.disabled).toBe(true);
  await act(async () => root.render(<Harness value={agentTarget(ds, "xhigh")} onChange={(target) => changes.push(target)} />));
  expect(changes).toEqual([agentTarget(ds)]);
});

it("leaves the Claude effort card as it was, Fast included", async () => {
  await load("cl-1");
  const changes: ChatTarget[] = [];
  let value: ChatTarget = agentTarget(ds);
  const render = (request: number) => act(async () => root.render(<Harness value={value} request={request} agents={[ds]}
    onChange={(target) => { changes.push(target); value = target; }} />));
  await render(0);
  await render(1);
  const tab = Array.from(host.querySelectorAll<HTMLElement>("[role=tab]")).find((row) => row.textContent?.includes("Claude"))!;
  await act(async () => tab.click());
  const row = Array.from(host.querySelectorAll<HTMLElement>("[role=option]")).find((option) => option.textContent?.includes("Varsayılan"))!;
  await act(async () => row.click());
  await render(1);
  expect(changes.at(-1)).toEqual({ kind: "brand", brand: "claude", fast: false });
  expect(host.querySelector('[aria-label="Fast"]')).not.toBeNull();
  expect(host.querySelector('[aria-label="Efor düzeyi"]')).not.toBeNull();
});
