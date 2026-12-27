import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ModelPickerPanel, pickerProviders, reasoningEffortsForTarget, type ChatTarget } from "@/components/app/model-picker";
import { providerName } from "@/lib/provider-usage";
import { usageLimitTitle } from "@/lib/usage-limit";
import type { AccountStatus, Agent, Provider } from "@/lib/api";

vi.mock("@/components/app/agent-avatar", () => ({ AgentAvatar: () => <span /> }));

const providers = [
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
  { id: "openrouter", label: "OpenRouter", unit: "", kind: "api", logo_id: "openrouter" },
] as Provider[];
const accounts = [{ id: "or-1", brand: "openrouter", model: null, active: true, in_cooldown: false, cooldown_until: null }] as AccountStatus[];
const agent = (id: string, name: string, brand: string) => ({ id, name, brand, disabled: false }) as unknown as Agent;
const agents = [agent("a1", "Router", "openrouter"), agent("a2", "Marketer", "claude")];
let root: Root, host: HTMLDivElement, selected: ChatTarget[];
const options = () => Array.from(host.querySelectorAll<HTMLElement>("[role=option]"));
async function mount(requireExplicitModel: boolean) {
  selected = [];
  await act(async () => root.render(<ModelPickerPanel agents={agents} catalog={{ providers, accounts }} value={null} requireExplicitModel={requireExplicitModel}
    searchRef={createRef<HTMLInputElement>()} onSelect={(target) => selected.push(target)} onCatalogLoaded={() => {}} />));
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

// H3.1f-2: such an agent's main chat runs on the gateway's native loop. The provider itself is still no brand
// target (a main chat of a bare brand needs a CLI).
it("offers such an agent to the main chat and says what its chat lacks; not the bare provider", async () => {
  expect(pickerProviders(providers, false).map((provider) => provider.id)).toEqual(["claude"]);
  await mount(false);
  const [router, marketer] = options();
  expect(router.getAttribute("aria-disabled")).toBeNull();
  expect(router.textContent).toContain("varsayılan · openrouter");
  expect(router.title).toBe("Ekleyebileceğin dosya türleri, sıkıştırma ve efor seçimi modele göre değişir.");
  expect(marketer.title).toBe("");
  expect(marketer.textContent).toContain("claude");
  await act(async () => router.click());
  expect(selected).toEqual([{ kind: "agent", agent: agents[0] }]);
  // Enter takes the first one.
  await act(async () => { host.querySelector("input")!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })); });
  expect(selected.at(-1)).toEqual({ kind: "agent", agent: agents[0] });
});

it("lets an automation use the agent, without the chat's note", async () => {
  await mount(true);
  expect(options()[0].title).toBe("");
  await act(async () => options()[0].click());
  expect(selected).toEqual([{ kind: "agent", agent: agents[0] }]);
});

it("has no effort for these brands and names them everywhere", () => {
  expect(reasoningEffortsForTarget({ kind: "brand", brand: "openrouter", model: "x" }, accounts)).toEqual([]);
  expect(providerName("moonshot")).toBe("Kimi (Moonshot)");
  expect(providerName("bilinmeyen")).toBe("bilinmeyen");
  expect(providerName("__proto__")).toBe("__proto__");
  expect(usageLimitTitle("openrouter")).toBe("OpenRouter kullanım limiti doldu");
});
