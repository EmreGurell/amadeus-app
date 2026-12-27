import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AgentApprovalMode } from "@/components/app/customize/agent-approval-mode";
import { agentFormFrom } from "@/components/app/customize/agent-dialog-types";
import { saveAgent } from "@/components/app/customize/agent-dialog-helpers";
import type { AdminAgent } from "@/hooks/use-agents-admin";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson, ApiError: class extends Error {} }));

function EditorHarness() {
  const [form, setForm] = useState(agentFormFrom);
  return <AgentApprovalMode form={form} onChange={setForm} />;
}

describe("agent approval mode", () => {
  let root: Root;
  let container: HTMLDivElement;
  beforeEach(() => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    mocks.apiJson.mockReset().mockResolvedValue({});
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(() => { act(() => root.unmount()); container.remove(); });

  it("defaults to ask, selects all three cards and shows the warning only for full_auto", () => {
    act(() => root.render(<EditorHarness />));
    const radios = [...container.querySelectorAll<HTMLInputElement>('input[type="radio"]')];
    expect(container.querySelector('[role="radiogroup"]')?.getAttribute("aria-label")).toBe("Varsayılan onay modu");
    expect(radios.map((radio) => radio.value)).toEqual(["ask", "auto_risky", "full_auto"]);
    expect(radios[0].checked).toBe(true);
    expect(container.textContent).not.toContain("bu bir güvenlik duvarı değil");
    act(() => radios[1].click());
    expect(radios[1].checked).toBe(true);
    expect(container.textContent).not.toContain("bu bir güvenlik duvarı değil");
    act(() => radios[2].click());
    expect(radios[2].checked).toBe(true);
    expect(radios[2].closest("label")?.className).toContain("customize-accent");
    expect(container.textContent).toContain("bu bir güvenlik duvarı değil, kaza önleyicidir.");
    act(() => radios[0].click());
    expect(container.textContent).not.toContain("bu bir güvenlik duvarı değil");
  });

  it("loads a saved mode and includes it in the existing PUT and POST bodies", async () => {
    const agent = { id: "coder", name: "Coder", brand: "claude", extra_args: [], approval_mode: "auto_risky" } as AdminAgent;
    expect(agentFormFrom(agent).approvalMode).toBe("auto_risky");
    const form = { ...agentFormFrom(agent), name: "Coder", persona: "p", task: "t", approvalMode: "full_auto" as const };
    await saveAgent(agent, form);
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "PUT", "/agents/coder", expect.objectContaining({ approval_mode: "full_auto" }));
    await saveAgent(undefined, { ...form, approvalMode: "ask" });
    expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "POST", "/agents", expect.objectContaining({ approval_mode: "ask" }));
  });
});
