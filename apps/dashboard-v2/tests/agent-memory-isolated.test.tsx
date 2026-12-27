import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AgentPolicyStep } from "@/components/app/customize/agent-policy-step";
import { agentFormFrom, type AgentForm } from "@/components/app/customize/agent-dialog-types";
import { saveAgent } from "@/components/app/customize/agent-dialog-helpers";
import type { AdminAgent } from "@/hooks/use-agents-admin";

const mocks = vi.hoisted(() => ({
  apiJson: vi.fn(),
  onBackendReady: vi.fn(async () => () => {}),
  onGatewayReady: vi.fn(async () => () => {}),
}));

vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  ApiError: class extends Error {},
  onBackendReady: mocks.onBackendReady,
  onGatewayReady: mocks.onGatewayReady,
}));

function agentWith(fields: Partial<AdminAgent>): AdminAgent {
  return { id: "hera", name: "Hera", brand: "claude", persona: "p", task: "t", extra_args: [], ...fields } as AdminAgent;
}

function PolicyHarness({ initial, onForm }: { initial: AgentForm; onForm?: (form: AgentForm) => void }) {
  const [form, setForm] = useState(initial);
  return <AgentPolicyStep agents={[]} form={form} onChange={(next) => { setForm(next); onForm?.(next); }} />;
}

function isolationSwitch(container: HTMLElement): HTMLButtonElement | null {
  return container.querySelector<HTMLButtonElement>('button[role="switch"][aria-label="Yalıtılmış bellek"]');
}

describe("agent memory isolation", () => {
  let root: Root;
  let container: HTMLDivElement;

  beforeEach(() => {
    mocks.apiJson.mockReset().mockResolvedValue({ scopes: [] });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(() => { act(() => root.unmount()); container.remove(); });

  it.each([
    ["true", agentWith({ memory_isolated: true }), "true"],
    ["false", agentWith({ memory_isolated: false }), "false"],
    ["missing (older backend)", agentWith({}), "false"],
  ])("shows the saved value when the field is %s", async (_label, agent, expected) => {
    await act(async () => { root.render(<PolicyHarness initial={agentFormFrom(agent)} />); });
    const toggle = isolationSwitch(container);
    expect(toggle).not.toBeNull();
    expect(toggle?.getAttribute("aria-checked")).toBe(expected);
  });

  it("shows the label and the description next to the memory fields", async () => {
    await act(async () => { root.render(<PolicyHarness initial={agentFormFrom()} />); });
    expect(container.textContent).toContain("Yalıtılmış bellek");
    expect(container.textContent).toContain("Ortak belleği görmez ve ona yazamaz.");
    expect(container.textContent).toContain("Başka botların sohbet geçmişinde arayamaz");
    const options = [...container.querySelectorAll("option")].map((option) => [option.value, option.textContent]);
    expect(options).toContainEqual(["none", "Yalnız okur"]);
  });

  it("flips the form value and sends memory_isolated in the PUT body", async () => {
    const agent = agentWith({ memory_isolated: false, memory_write_policy: "direct" });
    let latest = agentFormFrom(agent);
    await act(async () => { root.render(<PolicyHarness initial={latest} onForm={(form) => { latest = form; }} />); });
    act(() => isolationSwitch(container)?.click());
    expect(isolationSwitch(container)?.getAttribute("aria-checked")).toBe("true");
    expect(latest.memoryIsolated).toBe(true);

    mocks.apiJson.mockReset().mockResolvedValue({});
    await saveAgent(agent, latest);
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PUT", "/agents/hera", expect.objectContaining({ memory_isolated: true, memory_write_policy: "direct" }));

    act(() => isolationSwitch(container)?.click());
    await saveAgent(agent, latest);
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PUT", "/agents/hera", expect.objectContaining({ memory_isolated: false }));
  });

  it("keeps isolation when a save changes another field", async () => {
    const agent = agentWith({ memory_isolated: true });
    mocks.apiJson.mockReset().mockResolvedValue({});
    await saveAgent(agent, { ...agentFormFrom(agent), name: "Hera 2", memoryWritePolicy: "none" });
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PUT", "/agents/hera", expect.objectContaining({ name: "Hera 2", memory_write_policy: "none", memory_isolated: true }));
  });

  it("creates agents unisolated by default", async () => {
    expect(agentFormFrom().memoryIsolated).toBe(false);
    mocks.apiJson.mockReset().mockResolvedValue({});
    await saveAgent(undefined, { ...agentFormFrom(), id: "new", name: "New", persona: "p", task: "t" });
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "POST", "/agents", expect.objectContaining({ id: "new", memory_isolated: false }));
  });
});
