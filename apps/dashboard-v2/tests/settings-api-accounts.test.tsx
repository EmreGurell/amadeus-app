import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { readFileSync } from "node:fs";
import { SettingsAccounts } from "@/components/app/settings-accounts";
import { ApiError, type AccountStatus, type Provider } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson };
});
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => async () => true }));

// What the backend serves.
const providers = JSON.parse(readFileSync("../dashboard/backend/src/providers/catalog.data.json", "utf8")).providers as Provider[];
const presets = providers.filter((provider) => provider.kind === "api");
let accounts: AccountStatus[];
let refuse: ((method: string, body: Record<string, unknown>) => ApiError | null) | null;
let models: () => Promise<unknown>;
let root: Root, host: HTMLDivElement;

const writes = () => mocks.apiJson.mock.calls.filter((call) => call[0] === "backend" && call[1] !== "GET");
const button = (text: string, scope: ParentNode = host) => Array.from(scope.querySelectorAll("button")).find((item) => item.textContent === text) as HTMLButtonElement;
const row = (label: string) => Array.from(host.querySelectorAll("section section")).find((section) => section.querySelector(".text-\\[14px\\]")?.textContent === label)!;
const field = (label: string) => {
  const node = Array.from(host.querySelectorAll("label")).find((item) => item.textContent === label);
  return node ? document.getElementById(node.htmlFor) as HTMLInputElement : null;
};
async function flush() { await act(async () => { for (let i = 0; i < 6; i += 1) await Promise.resolve(); }); }
async function click(node: Element) { await act(async () => { (node as HTMLElement).click(); }); await flush(); }
async function type(input: HTMLInputElement, text: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, text);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function open(label: string) {
  await act(async () => root.render(<SettingsAccounts />));
  await flush();
  await click(row(label).querySelector("button")!);
}

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  accounts = [];
  refuse = null;
  models = async () => ({ account_id: "x", models: [] });
  mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, path: string, body: Record<string, unknown>) => {
    if (service === "ollama") return { models: [] };
    if (service === "gateway" && path === "/v1/cli-updates") return { enabled: false, tools: [] };
    if (service === "gateway") return models();
    if (path === "/accounts/providers") return { providers };
    if (method === "GET") return accounts;
    const error = refuse?.(method, body);
    if (error) throw error;
    const base = { active: true, in_cooldown: false, cooldown_until: null };
    if (method === "POST") accounts = [...accounts, { ...base, model: null, ...body, api_key: undefined, auth: body.api_key ? "api-key" : "subscription-cli", secret_ref: body.api_key ? "account-1.key" : null } as unknown as AccountStatus];
    return {};
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it.each(presets.map((provider) => [provider.label, provider] as const))("%s: its own row, a ready address, and no CLI login", async (label, provider) => {
  await open(label);
  expect(row(label).querySelector("svg")).not.toBeNull();
  expect(mocks.apiJson.mock.calls.some((call) => String(call[2]).includes("/login"))).toBe(false);
  const url = field(provider.base_url ? "Taban URL" : "Taban URL (zorunlu)")!;
  expect(url.value).toBe(provider.base_url ?? "");
  const key = field(provider.key_required ? "API anahtarı" : "API anahtarı (isteğe bağlı)")!;
  expect(key.type).toBe("password");
  expect(field("Hesap adı")!.value).toBe(`${provider.id}-1`);
  expect(button("Kaydet").disabled).toBe(Boolean(provider.key_required) || !provider.base_url);
  expect(row(label).textContent).toContain("ana sohbette, grup sohbetinde, yardımcı bot olarak ve görevlerde");
  expect(row(label).textContent).toContain("Ekleyebileceğin dosya türleri, sıkıştırma ve efor seçimi modele göre değişir.");
  expect(row(label).textContent).not.toContain("henüz çalıştırmıyor");

  if (!provider.base_url) await type(url, "http://127.0.0.1:11434/v1");
  if (provider.key_required) await type(key, "sk-gizli-1");
  expect(button("Kaydet").disabled).toBe(false);
  await click(button("Kaydet"));
  expect(writes()).toEqual([["backend", "POST", "/accounts", {
    id: `${provider.id}-1`, brand: provider.id,
    ...(provider.base_url ? {} : { base_url: "http://127.0.0.1:11434/v1" }),
    ...(provider.key_required ? { api_key: "sk-gizli-1" } : {}),
  }]]);
  // Saved: the form is gone, the row says what it has, the key is nowhere.
  expect(field("Hesap adı")).toBeNull();
  expect(row(label).textContent).toContain(provider.key_required ? "Anahtar kayıtlı" : "Anahtarsız");
  expect(host.innerHTML).not.toContain("sk-gizli-1");
});

it("sends a changed address and a hand-written default model, and shows the server's refusal as it is", async () => {
  await open("OpenRouter");
  await type(field("Taban URL")!, " https://vekil.example/v1/chat/completions ");
  await type(field("API anahtarı")!, "sk-1");
  await type(field("Varsayılan model (isteğe bağlı)")!, "vendor/m");
  refuse = () => new ApiError(400, JSON.stringify({ message: "openrouter-1: openrouter hesabının base_url değeri geçersiz", statusCode: 400 }));
  await click(button("Kaydet"));
  expect(host.querySelector("form [role=alert]")!.textContent).toBe("openrouter-1: openrouter hesabının base_url değeri geçersiz");
  expect(field("API anahtarı")!.value).toBe("sk-1");
  refuse = null;
  await click(button("Kaydet"));
  // The address rule is the gateway's: what was written is what is sent.
  expect(writes().at(-1)![3]).toEqual({ id: "openrouter-1", brand: "openrouter", base_url: "https://vekil.example/v1/chat/completions", model: "vendor/m", api_key: "sk-1" });
});

it("edits an account: the key is only said to be there, kept when left blank and replaced when written", async () => {
  accounts = [{ id: "or-1", brand: "openrouter", active: true, in_cooldown: false, cooldown_until: null, model: "vendor/m", auth: "api-key", secret_ref: "account-1.key", base_url: null }];
  models = async () => ({ account_id: "or-1", models: [{ id: "vendor/m", label: "M", fast_supported: false }, { id: "vendor/n", label: "N", fast_supported: false }] });
  await open("OpenRouter");
  expect(row("OpenRouter").textContent).toContain("https://openrouter.ai/api/v1 · Anahtar kayıtlı · vendor/m");
  await click(button("Düzenle"));
  expect(field("Hesap adı")).toBeNull();
  const key = field("API anahtarı")!;
  expect(key.value).toBe("");
  expect(key.placeholder).toContain("Kayıtlı");
  // The saved account has a list.
  await act(async () => field("Varsayılan model (isteğe bağlı)")!.focus());
  const options = Array.from(host.querySelectorAll("[role=option]"));
  expect(options.map((option) => option.textContent)).toEqual(["Mvendor/m", "Nvendor/n"]);
  await click(options[1]);
  await click(button("Kaydet"));
  expect(writes()).toEqual([["backend", "PUT", "/accounts/or-1", { base_url: "", model: "vendor/n" }]]);

  await click(button("Düzenle"));
  await type(field("API anahtarı")!, "sk-yeni");
  await click(button("Kaydet"));
  expect(writes()[1]).toEqual(["backend", "PUT", "/accounts/or-1", { base_url: "", model: "vendor/m", api_key: "sk-yeni" }]);
});

it("asks for the key again when the address of a stored one changes", async () => {
  accounts = [
    { id: "or-1", brand: "openrouter", active: true, in_cooldown: false, cooldown_until: null, model: null, auth: "api-key", secret_ref: "k", base_url: null },
    { id: "oc-1", brand: "openai-compat", active: true, in_cooldown: false, cooldown_until: null, model: null, auth: "api-key", secret_ref: "k", base_url: "https://llm.example/v1" },
  ];
  await open("OpenRouter");
  await click(button("Düzenle"));
  const url = field("Taban URL")!;
  for (const same of ["https://openrouter.ai/api/v1/", " https://openrouter.ai/api/v1/chat/completions", ""]) {
    await type(url, same);
    expect(button("Kaydet").disabled).toBe(false);
  }
  await type(url, "https://vekil.example/v1");
  expect(button("Kaydet").disabled).toBe(true);
  expect(host.textContent).toContain("Taban URL değişti: anahtarı yeniden yaz.");
  expect(field("API anahtarı")!.required).toBe(true);
  await type(field("API anahtarı")!, "sk-yeni");
  await click(button("Kaydet"));
  expect(writes()).toEqual([["backend", "PUT", "/accounts/or-1", { base_url: "https://vekil.example/v1", model: "", api_key: "sk-yeni" }]]);

  // Where a key is optional, a stored one is not.
  await click(row("OpenRouter").querySelector("button")!);
  await click(row("Özel (OpenAI uyumlu)").querySelector("button")!);
  await click(button("Düzenle", row("Özel (OpenAI uyumlu)")));
  await type(field("Taban URL (zorunlu)")!, "https://baska.example/v1");
  expect(button("Kaydet", row("Özel (OpenAI uyumlu)")).disabled).toBe(true);
});

it("asks for the models again after an edit, and takes a model by hand when there is no list", async () => {
  accounts = [{ id: "oc-edit", brand: "openai-compat", active: true, in_cooldown: false, cooldown_until: null, model: null, auth: "subscription-cli", secret_ref: null, base_url: "http://127.0.0.1:1/v1" }];
  let lists = 0;
  models = async () => {
    lists += 1;
    if (lists === 2) throw new ApiError(502, JSON.stringify({ error: "Sağlayıcıya ulaşılamadı" }));
    return { account_id: "oc-edit", models: [{ id: "a", label: "a", fast_supported: false }] };
  };
  await open("Özel (OpenAI uyumlu)");
  await click(button("Düzenle"));
  expect(lists).toBe(1);
  await type(field("Taban URL (zorunlu)")!, "http://127.0.0.1:2/v1");
  await click(button("Kaydet"));
  await click(button("Düzenle"));
  expect(lists).toBe(2);
  expect(row("Özel (OpenAI uyumlu)").textContent).toContain("Sağlayıcıya ulaşılamadı Model adını elle yazabilirsin.");
  await type(field("Varsayılan model (isteğe bağlı)")!, "elle/yazilan");
  await click(button("Kaydet"));
  expect(writes().at(-1)![3]).toMatchObject({ model: "elle/yazilan" });
});

it("says in words why an account could not be deleted", async () => {
  accounts = [{ id: "or-1", brand: "openrouter", active: true, in_cooldown: false, cooldown_until: null, model: null, auth: "api-key", secret_ref: "k", base_url: null }];
  refuse = () => new ApiError(502, JSON.stringify({ message: "sohbet servisine ulaşılamıyor", statusCode: 502 }));
  await open("OpenRouter");
  await click(host.querySelector('[aria-label="or-1 hesabını sil"]')!);
  expect(row("OpenRouter").querySelector("[role=alert]")!.textContent).toBe("sohbet servisine ulaşılamıyor");
});
