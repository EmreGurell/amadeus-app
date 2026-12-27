import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { readFileSync } from "node:fs";
import { AgentRuntimeStep } from "@/components/app/customize/agent-runtime-step";
import { apiErrorText, validationIssue } from "@/components/app/customize/agent-dialog-helpers";
import { agentFormFrom, type AgentForm } from "@/components/app/customize/agent-dialog-types";
import { ApiError, type AccountStatus, type Provider } from "@/lib/api";
import { NATIVE_CHAT_LIMITS } from "@/lib/provider-brands";

const providers = JSON.parse(readFileSync("../dashboard/backend/src/providers/catalog.data.json", "utf8")).providers as Provider[];
const account = (id: string, brand: string, model: string | null = null): AccountStatus => ({ id, brand, model, active: true, in_cooldown: false, cooldown_until: null });
const accounts = [account("claude-1", "claude"), account("or-1", "openrouter"), account("oc-1", "openai-compat", "qwen3:8b")];
const filled = (over: Partial<AgentForm>): AgentForm => ({ ...agentFormFrom(), id: "a", name: "A", persona: "p", task: "t", ...over });

let root: Root, host: HTMLDivElement, form: AgentForm;
function Harness({ initial }: { initial: AgentForm }) {
  const [current, setCurrent] = useState(initial);
  form = current;
  return <AgentRuntimeStep accounts={accounts} catalogError="Sağlayıcıya ulaşılamadı" catalogState="error" form={current} models={[]}
    onChange={setCurrent} onRetryCatalog={() => {}} onRetryProviders={() => {}} providers={providers} providersReady />;
}
const buttons = () => Array.from(host.querySelectorAll("button"));
const engine = (label: string) => buttons().find((item) => item.textContent === label)!;
const brand = (label: string) => buttons().find((item) => item.textContent?.startsWith(label));
async function render(initial: AgentForm) { await act(async () => root.render(<Harness initial={initial} />)); }
async function click(node: Element) { await act(async () => (node as HTMLElement).click()); }

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("offers a provider without a CLI once it has an account, on the native engine only", async () => {
  await render(filled({ engine: "bridge" }));
  expect(engine("Kendi programı").disabled).toBe(false);
  expect(brand("DeepSeek")).toBeUndefined();
  expect(brand("OpenRouter")!.textContent).toBe("OpenRouter1 hesap");
  await click(brand("OpenRouter")!);
  expect(form).toMatchObject({ brand: "openrouter", engine: "native", model: "" });
  expect(engine("Kendi programı").disabled).toBe(true);
  expect(engine("Köprü").disabled).toBe(true);
  expect(engine("Amadeus").disabled).toBe(false);
  expect(host.textContent).toContain("ana sohbette, grup sohbetinde, yardımcı bot olarak ve görevlerde çalışır");
  expect(host.textContent).toContain("Ekleyebileceğin dosya türleri, sıkıştırma ve efor seçimi modele göre değişir.");
  // The gateway gives a native agent PDFs when it can (H3.6e); no fixed "no PDF" here.
  expect(host.textContent).not.toMatch(/PDF eki henüz yok/);
  // Back to a CLI brand: native would be refused on its login.
  await click(brand("Claude")!);
  expect(form).toMatchObject({ brand: "claude", engine: "" });
  expect(engine("Kendi programı").disabled).toBe(false);
});

it("says so when a saved agent has an engine its provider cannot run", async () => {
  await render(filled({ brand: "openrouter", engine: "cli" }));
  expect(host.textContent).toContain("Kayıtlı motor bu sağlayıcıda çalışmaz; Amadeus'u seç.");
});

it("takes the model by hand when the list cannot be read, and shows the account's default", async () => {
  await render(filled({ brand: "openai-compat", engine: "native" }));
  const input = host.querySelector<HTMLInputElement>('[role=combobox]')!;
  expect(input.placeholder).toBe("Hesabın varsayılanı · qwen3:8b");
  expect(host.textContent).toContain("Sağlayıcıya ulaşılamadı Model adını elle yazabilirsin.");
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "vendor/x");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  expect(form.model).toBe("vendor/x");
  // No effort choice on the agent: it is chosen per chat (H3.6d); only the limits text names it.
  expect((host.textContent ?? "").replace(NATIVE_CHAT_LIMITS, "")).not.toMatch(/efor|effort/i);
  expect(host.querySelector('[aria-label*="Efor"], [aria-label*="efor"]')).toBeNull();
});

it("refuses at save what the gateway would refuse at the first turn", () => {
  const issue = (over: Partial<AgentForm>) => validationIssue(filled(over), true, true, providers, accounts);
  expect(issue({ brand: "openrouter", engine: "native", model: "vendor/x" })).toBeNull();
  expect(issue({ brand: "openrouter", engine: "", model: "vendor/x" })).toBeNull();
  expect(issue({ brand: "openrouter", engine: "bridge", model: "vendor/x" })).toEqual({ message: "Bu sağlayıcının kendi programı yok; motor olarak Amadeus'u seç", step: "runtime" });
  expect(issue({ brand: "openrouter", engine: "cli", model: "vendor/x" })?.step).toBe("runtime");
  expect(issue({ brand: "openrouter", engine: "native" })?.message).toContain("Model seçin");
  expect(issue({ brand: "openai-compat", engine: "native" })).toBeNull();
  expect(issue({ brand: "claude", engine: "bridge" })).toBeNull();
  expect(issue({ brand: "copilot" })?.message).toContain("artık listede yok");
});

it("reads the gateway's error text", () => {
  expect(apiErrorText(new ApiError(502, '{"error":"Sağlayıcıya ulaşılamadı"}'))).toBe("Sağlayıcıya ulaşılamadı");
  expect(apiErrorText(new ApiError(400, '{"message":["a","b"]}'))).toBe("a · b");
});
