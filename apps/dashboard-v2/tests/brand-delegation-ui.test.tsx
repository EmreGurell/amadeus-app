import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { AgentEditorPage } from "@/components/app/customize/agent-editor-page";
import { AgentPolicyStep } from "@/components/app/customize/agent-policy-step";
import { agentFormFrom } from "@/components/app/customize/agent-dialog-types";
import { saveAgent } from "@/components/app/customize/agent-dialog-helpers";
import { ClaudeLogoIcon, CodexBrandLogoIcon } from "@/components/app/icons";
import type { AdminAgent } from "@/hooks/use-agents-admin";

const mocks = vi.hoisted(() => ({
  apiJson: vi.fn(), invoke: vi.fn(), refresh: vi.fn(),
  onDirtyChange: vi.fn(), onNavigateToList: vi.fn(),
  agents: [] as AdminAgent[],
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson }));
vi.mock("@/hooks/use-agents-admin", () => ({
  useAgentsAdmin: () => ({ agents: mocks.agents, status: "ready", refresh: mocks.refresh }),
}));
vi.mock("@/hooks/use-skills", () => ({
  useSkills: () => ({ skills: [], status: "ready", refresh: mocks.refresh }),
}));
vi.mock("@/hooks/use-vault-scopes", () => ({
  useVaultScopes: () => ({ scopes: [], loading: false, error: false }),
}));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => vi.fn() }));
vi.mock("@/components/app/model-picker", async (original) => ({ ...await original<object>(),
  useModelPickerCatalog: () => ({
    providers: [{ id: "claude", label: "Claude", kind: "cloud_cli" }],
    accounts: [], loaded: true, refresh: mocks.refresh,
  }),
}));

const owner = {
  id: "manager", name: "Manager", brand: "claude", engine: null, disabled: false,
  persona: "Coordinates work", task: "Delegate coding", extra_args: [],
  delegation_enabled: true, delegation_allowed_agents: [],
} as AdminAgent;
const worker = { ...owner, id: "worker", name: "Worker" };
const registeredCodex = { ...owner, id: "codex", name: "Registered Codex", brand: "codex" };

function PolicyHarness({ agent = owner, agents = [owner, worker] }: { agent?: AdminAgent; agents?: AdminAgent[] }) {
  const [form, setForm] = useState(() => agentFormFrom(agent));
  return <AgentPolicyStep agents={agents} form={form} onChange={setForm} />;
}

let container: HTMLDivElement;
let root: Root;
async function render(node: ReactNode) {
  await act(async () => root.render(node));
}
async function search(query: string) {
  const input = container.querySelector<HTMLInputElement>('[aria-label="Bot ekle"]')!;
  await act(async () => {
    input.focus();
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, query);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
function option(id: string) {
  return [...container.querySelectorAll<HTMLButtonElement>("button")]
    .find((button) => button.lastElementChild?.textContent === id);
}
function chip(name: string) {
  return container.querySelector(`[aria-label="${name} iş verme iznini kaldır"]`)?.parentElement;
}
function expectLogo(parent: ParentNode | undefined, name: string, Icon: typeof ClaudeLogoIcon) {
  const avatar = parent?.querySelector(`[aria-label="${name} marka avatarı"]`);
  const expected = document.createElement("div");
  expected.innerHTML = renderToStaticMarkup(<Icon />);
  expect(avatar?.querySelector("svg")?.innerHTML).toBe(expected.querySelector("svg")!.innerHTML);
}
async function renderEditor(agent: AdminAgent, others: AdminAgent[] = []) {
  mocks.agents = [agent, ...others];
  await render(<AgentEditorPage editor={{ mode: "edit", id: agent.id }}
    onDirtyChange={mocks.onDirtyChange} onNavigateToList={mocks.onNavigateToList} />);
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.apiJson.mockReset().mockImplementation(async (_service, _method, _path, body) => ({ ...owner, ...body }));
  mocks.invoke.mockReset().mockImplementation(async (command: string) => {
    if (command === "avatar_storage_available") return true;
    return command === "avatar_library_list" ? [] : null;
  });
  mocks.refresh.mockReset().mockResolvedValue(true);
  mocks.onDirtyChange.mockReset();
  mocks.onNavigateToList.mockReset();
  mocks.agents = [];
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
});

describe("brand delegation selector", () => {
  it("finds Codex by name and adds a named chip with the provider logo", async () => {
    await render(<PolicyHarness />);
    await search("codex");
    const codex = option("brand:codex");
    expect(codex).toBeDefined();
    expect(codex?.textContent).toContain("Codex");
    expectLogo(codex, "Codex", CodexBrandLogoIcon);
    await act(async () => codex!.click());
    expect(chip("Codex")?.textContent).toBe("Codex");
    expectLogo(chip("Codex"), "Codex", CodexBrandLogoIcon);
    await search("codex");
    expect(option("brand:codex")).toBeUndefined();
  });

  it.each([["claude", "brand:claude"], ["brand:claude", "brand:claude"], ["brand:codex", "brand:codex"]])(
    "finds a brand by the name or ID query %s", async (query, id) => {
      await render(<PolicyHarness />);
      await search(query);
      expect(option(id)).toBeDefined();
    },
  );

  it("finds both brands with marka while keeping self and disabled agents excluded", async () => {
    const disabled = { ...worker, id: "disabled", name: "Disabled", disabled: true };
    await render(<PolicyHarness agents={[owner, worker, disabled]} />);
    await search("marka");
    expect(option("brand:claude")).toBeDefined();
    expect(option("brand:codex")).toBeDefined();
    expect(option(worker.id)).toBeUndefined();
    await search("");
    expect(option(worker.id)).toBeDefined();
    expect(option(owner.id)).toBeUndefined();
    expect(option(disabled.id)).toBeUndefined();
  });

  it("loads a saved Claude chip, hides the selected brand and allows removing it", async () => {
    const saved = { ...owner, delegation_allowed_agents: ["brand:claude"] };
    await render(<PolicyHarness agent={saved} />);
    expect(chip("Claude")?.textContent).toBe("Claude");
    expectLogo(chip("Claude"), "Claude", ClaudeLogoIcon);
    await search("claude");
    expect(option("brand:claude")).toBeUndefined();
    await act(async () => container.querySelector<HTMLButtonElement>('[aria-label="Claude iş verme iznini kaldır"]')!.click());
    expect(chip("Claude")).toBeUndefined();
    expect(option("brand:claude")).toBeDefined();
    expect(saved.delegation_allowed_agents).toEqual(["brand:claude"]);
  });

  it("keeps a registered codex agent separate from brand:codex", async () => {
    await render(<PolicyHarness agents={[owner, registeredCodex]} />);
    await search("codex");
    const registered = option("codex");
    expect(registered?.textContent).toContain("Registered Codex");
    expect(registered?.querySelector('img[alt="Registered Codex avatarı"]')).not.toBeNull();
    expect(registered?.querySelector('[aria-label="Registered Codex marka avatarı"]')).toBeNull();
    expect(option("brand:codex")).toBeDefined();
    await act(async () => registered!.click());
    expect(chip("Registered Codex")?.textContent).toContain("Registered Codex");
    await search("codex");
    expect(option("codex")).toBeUndefined();
    await act(async () => option("brand:codex")!.click());
    expect(chip("Registered Codex")).toBeDefined();
    expect(chip("Codex")?.textContent).toBe("Codex");
    expectLogo(chip("Codex"), "Codex", CodexBrandLogoIcon);
  });
});

describe("brand delegation persistence", () => {
  it.each(["POST", "PUT"] as const)("preserves brand:codex in %s and after reopening the form", async (method) => {
    const form = { ...agentFormFrom(owner), delegationAllowedAgents: ["brand:codex"] };
    const saved = await saveAgent(method === "PUT" ? owner : undefined, form);
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", method, method === "PUT" ? "/agents/manager" : "/agents",
      expect.objectContaining({ delegation_allowed_agents: ["brand:codex"] }));
    expect(agentFormFrom(saved).delegationAllowedAgents).toEqual(["brand:codex"]);
    await render(<PolicyHarness agent={saved} />);
    expect(chip("Codex")?.textContent).toBe("Codex");
    await search("codex");
    expect(option("brand:codex")).toBeUndefined();
  });

  it.each(["POST", "PUT"] as const)("preserves mixed target order in %s and filters only self", async (method) => {
    const ids = [worker.id, owner.id, "brand:codex", registeredCodex.id, "brand:claude"];
    await saveAgent(method === "PUT" ? owner : undefined, { ...agentFormFrom(owner), delegationAllowedAgents: ids });
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", method, method === "PUT" ? "/agents/manager" : "/agents",
      expect.objectContaining({ delegation_allowed_agents: [worker.id, "brand:codex", "codex", "brand:claude"] }));
    expect(ids).toEqual([worker.id, owner.id, "brand:codex", "codex", "brand:claude"]);
  });
});

describe("brand delegation editor preview", () => {
  it("shows Açık · Codex for a saved brand:codex target", async () => {
    await renderEditor({ ...owner, delegation_allowed_agents: ["brand:codex"] });
    const preview = container.querySelector('[aria-label="Bot önizlemesi"]');
    expect(preview?.textContent).toContain("Açık · Codex");
    expect(preview?.textContent).not.toContain("brand:codex");
  });

  it("keeps registered names beside brand names in the preview", async () => {
    await renderEditor({ ...owner, delegation_allowed_agents: ["codex", "brand:codex"] }, [registeredCodex]);
    expect(container.querySelector('[aria-label="Bot önizlemesi"]')?.textContent).toContain("Açık · Registered Codex, Codex");
  });
});
