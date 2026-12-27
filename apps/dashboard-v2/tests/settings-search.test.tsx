import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsSearch } from "@/components/app/settings-search";
import { SettingsDialog } from "@/components/app/settings-dialog";
import { sourceModelKey, type EmbeddingModelSelection, type SummaryModelSelection } from "@/hooks/use-search-settings";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
vi.mock("@/hooks/use-voice-dictation-support", () => ({ useVoiceDictationSupported: () => true }));
vi.mock("@/components/app/settings-general", () => ({ SettingsGeneral: () => <div>Genel sayfası</div> }));
vi.mock("@/components/app/settings-voice", () => ({ SettingsVoice: () => <div>Ses sayfası</div> }));
vi.mock("@/components/app/settings-accounts", () => ({ SettingsAccounts: () => <div>Hesap sayfası</div> }));
vi.mock("@/components/app/settings-usage", () => ({ SettingsUsage: () => <div>Kullanım sayfası</div> }));

const embeddingChoice = { account_id: "local", account_label: "Local", model: "bge-m3" };
const disabled: EmbeddingModelSelection = {
  configured: null, effective: { source: "none", account_id: "", model: "", model_key: "" }, progress: null,
};
const configured: EmbeddingModelSelection = {
  configured: embeddingChoice,
  effective: { ...embeddingChoice, model_key: "ollama:local:bge-m3", source: "configured" },
  progress: { indexed: 1, total: 3 },
};
const automaticSummary: SummaryModelSelection = {
  configured: null, effective: { source: "ollama", account_id: "local", model: "qwen:8b" },
};

describe("Settings → Arama", () => {
  let root: Root;
  let container: HTMLDivElement;
  let embedding: EmbeddingModelSelection;
  let summary: SummaryModelSelection;
  let choices: typeof embeddingChoice[];

  beforeEach(() => {
    embedding = structuredClone(disabled);
    summary = structuredClone(automaticSummary);
    choices = [embeddingChoice];
    mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string, path: string, body?: { account_id: string; model: string }) => {
      if (path === "/v1/sources/embedding-models") return choices;
      if (path === "/v1/sources/embedding-model") {
        if (method === "PUT") embedding = body?.model ? structuredClone(configured) : structuredClone(disabled);
        return structuredClone(embedding);
      }
      if (path === "/v1/sources/summary-model") {
        if (method === "PUT") summary = body?.model ? { configured: body, effective: { ...body, source: "configured" } } : structuredClone(automaticSummary);
        return structuredClone(summary);
      }
      if (path === "/v1/task-models/compaction") return { available: true, configured: null, status: "unset", accounts: [] };
      if (path === "/accounts") return [
        { id: "local", brand: "ollama", local: true, active: true }, { id: "cloud", brand: "claude", command: "claude", active: true },
        { id: "codex", brand: "codex", active: true }, { id: "inactive", brand: "ollama", active: false },
        { id: "api", brand: "claude", auth: "api-key", active: true }, { id: "remote", brand: "ollama", local: false, active: true },
      ];
      if (path.startsWith("/v1/models?")) {
        const account = new URLSearchParams(path.split("?")[1]).get("account_id");
        if (account === "local") return { account_id: account, models: [
          { id: "bge-m3", capabilities: ["embedding"] }, { id: "qwen:8b", capabilities: ["completion"] },
          { id: "nomic-old" }, { id: "all-minilm:latest" }, { id: "mxbai-large" },
          { id: "no-capabilities", capabilities: [] }, { id: "embed-and-chat", capabilities: ["embedding", "completion"] },
        ] };
        if (account === "cloud") return { account_id: account, models: [{ id: "claude-haiku", capabilities: ["completion"] }] };
        throw new Error("ineligible account catalog queried");
      }
      throw new Error("unexpected endpoint");
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => root.unmount());
    document.body.innerHTML = "";
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  async function renderPage() { await act(async () => { root.render(<SettingsSearch />); }); }
  async function choose(label: string, value: string) {
    await act(async () => {
      const select = container.querySelector<HTMLSelectElement>(`select[aria-label="${label}"]`)!;
      select.value = value;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
  }

  it("renders disabled search and only the scoped sections", async () => {
    await renderPage();
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Anlam araması modeli"]')?.value).toBe("__off__");
    expect(container.textContent).toContain("Şu an: qwen:8b");
    expect(container.textContent).not.toContain("Karar modeli");
    expect(container.textContent).not.toContain("OpenAI");
    expect(container.querySelector('[role="status"]')).toBeNull();
  });

  it("renders indexing, ready progress and a safe model error", async () => {
    embedding = structuredClone(configured);
    await renderPage();
    expect(container.textContent).toContain("Kaynaklar hazırlanıyor… · 1 / 3 parça hazır");
    expect(container.querySelector(".animate-spin")).not.toBeNull();
    await act(async () => root.unmount());
    root = createRoot(container);
    embedding = { ...configured, progress: { indexed: 3, total: 3 } };
    await renderPage();
    expect(container.textContent).toContain("Hazır · 3 / 3 parça hazır");
    expect(container.querySelector(".animate-spin")).toBeNull();
    await act(async () => root.unmount());
    root = createRoot(container);
    embedding = { ...configured, last_error: "Seçili model embedding desteklemiyor." };
    await renderPage();
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Seçili model embedding desteklemiyor.");
    expect(container.querySelector('[role="alert"]')?.className).toContain("text-error");
  });

  it("replaces an empty embedding selector with Ollama installation instructions", async () => {
    choices = [];
    await renderPage();
    expect(container.textContent).toContain("Bunun için bu bilgisayara küçük bir model kurulmalı.");
    expect(container.querySelector("code")?.textContent).toBe("ollama pull bge-m3");
    expect(container.querySelector('[aria-label="Anlam araması modeli"]')).toBeNull();
  });

  it("can disable a configured model that has disappeared from the catalog", async () => {
    choices = [];
    embedding = structuredClone(configured);
    await renderPage();
    await act(async () => { container.querySelector<HTMLButtonElement>("button")?.click(); });
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/embedding-model", { account_id: "", model: "" });
    expect(container.querySelector('[role="status"]')).toBeNull();
  });

  it("saves embedding selection immediately and disables using two empty strings", async () => {
    await renderPage();
    await choose("Anlam araması modeli", sourceModelKey(embeddingChoice));
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/embedding-model", { account_id: "local", model: "bge-m3" });
    expect(container.textContent).toContain("1 / 3 parça hazır");
    await choose("Anlam araması modeli", "__off__");
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/embedding-model", { account_id: "", model: "" });
  });

  it("allows disabling search even when the Ollama catalog is unavailable", async () => {
    embedding = structuredClone(configured);
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => path === "/v1/sources/embedding-models"
      ? Promise.reject(new Error("offline")) : original(service, method, path, body));
    await renderPage();
    expect(container.textContent).toContain("Ollama modelleri alınamadı.");
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Anlam araması modeli"]')?.disabled).toBe(false);
    await choose("Anlam araması modeli", "__off__");
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/embedding-model", { account_id: "", model: "" });
    expect(container.querySelector('[role="status"]')).toBeNull();
  });

  it("rolls a failed embedding save back and displays its Turkish API error", async () => {
    await renderPage();
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => method === "PUT"
      ? Promise.reject({ body: JSON.stringify({ error: "Model embedding desteklemiyor." }) })
      : original(service, method, path, body));
    await choose("Anlam araması modeli", sourceModelKey(embeddingChoice));
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Anlam araması modeli"]')?.value).toBe("__off__");
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Model embedding desteklemiyor.");
  });

  it("polls progress every five seconds while processing and stops when ready and when unmounted", async () => {
    vi.useFakeTimers();
    embedding = structuredClone(configured);
    await renderPage();
    const count = () => mocks.apiJson.mock.calls.filter(([, method, path]) => method === "GET" && path === "/v1/sources/embedding-model").length;
    expect(count()).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(4999); });
    expect(count()).toBe(1);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(count()).toBe(2);
    embedding = { ...configured, progress: { indexed: 3, total: 3 } };
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    expect(count()).toBe(3);
    await act(async () => { await vi.advanceTimersByTimeAsync(15000); });
    expect(count()).toBe(3);
    await act(async () => root.render(<div />));
    embedding = structuredClone(configured);
    await renderPage();
    expect(count()).toBe(4);
    await act(async () => root.render(<div />));
    await act(async () => { await vi.advanceTimersByTimeAsync(15000); });
    expect(count()).toBe(4);
  });

  it("keeps stale poll responses from replacing a saved model selection", async () => {
    vi.useFakeTimers();
    embedding = structuredClone(configured);
    await renderPage();
    let resolvePoll: (value: EmbeddingModelSelection) => void = () => {};
    const original = mocks.apiJson.getMockImplementation()!;
    let polling = true;
    mocks.apiJson.mockImplementation((service, method, path, body) => {
      if (polling && method === "GET" && path === "/v1/sources/embedding-model") return new Promise<EmbeddingModelSelection>((resolve) => { resolvePoll = resolve; });
      return original(service, method, path, body);
    });
    await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
    await choose("Anlam araması modeli", "__off__");
    polling = false;
    await act(async () => { resolvePoll(configured); });
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Anlam araması modeli"]')?.value).toBe("__off__");
    expect(container.querySelector('[role="status"]')).toBeNull();
  });

  it("uses chat models for summary, excludes Codex and embedding-only models, and saves Automatic", async () => {
    await renderPage();
    const select = container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')!;
    const text = Array.from(select.options).map((option) => option.textContent).join(" ");
    expect(text).toContain("Otomatik");
    expect(text).toContain("qwen:8b · Ollama");
    expect(text).toContain("claude-haiku · Claude");
    expect(text).toContain("embed-and-chat");
    for (const name of ["bge-m3", "nomic-old", "all-minilm", "mxbai", "no-capabilities", "Codex"]) expect(text).not.toContain(name);
    expect(mocks.apiJson.mock.calls.filter(([, , path]) => String(path).includes("account_id=codex"))).toHaveLength(0);
    expect(mocks.apiJson.mock.calls.filter(([, , path]) => /account_id=(api|remote)/.test(String(path)))).toHaveLength(0);
    await choose("Özet modeli", sourceModelKey({ account_id: "cloud", model: "claude-haiku" }));
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/summary-model", { account_id: "cloud", model: "claude-haiku" });
    expect(container.textContent).not.toContain("Şu an:");
    await choose("Özet modeli", "__automatic__");
    expect(container.textContent).toContain("Şu an: qwen:8b");
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/summary-model", { account_id: "", model: "" });
  });

  it("shows waiting summaries without an effective model and rolls failed summary saves back", async () => {
    summary = { configured: null, effective: { source: "none", account_id: "", model: "" } };
    await renderPage();
    expect(container.textContent).toContain("Şu an: yok (özetler beklemede)");
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => method === "PUT" ? Promise.reject(new Error("private transport URL")) : original(service, method, path, body));
    await choose("Özet modeli", sourceModelKey({ account_id: "cloud", model: "claude-haiku" }));
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')?.value).toBe("__automatic__");
    expect(container.textContent).toContain("Özet modeli kaydedilemedi.");
    expect(container.textContent).not.toContain("private transport");
  });

  it("keeps an unavailable summary selector enabled, warns, and can select another model", async () => {
    summary = { configured: { account_id: "local", model: "qwen:8b" },
      effective: { source: "unavailable", error: "Model kataloğuna ulaşılamıyor" } };
    await renderPage();
    const select = container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')!;
    expect(select.disabled).toBe(false);
    expect(select.value).toBe(sourceModelKey(summary.configured!));
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Model kataloğuna ulaşılamıyor");
    expect(container.querySelector('[role="alert"]')?.className).toContain("text-error");
    await choose("Özet modeli", sourceModelKey({ account_id: "cloud", model: "claude-haiku" }));
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/summary-model", { account_id: "cloud", model: "claude-haiku" });
    expect(container.textContent).not.toContain("Model kataloğuna ulaşılamıyor");
  });

  it("allows Automatic with unavailable summary catalogs", async () => {
    summary = { configured: { account_id: "local", model: "qwen:8b" },
      effective: { source: "unavailable", error: "Model kataloğuna ulaşılamıyor" } };
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => path.startsWith("/v1/models?")
      ? Promise.reject(new Error("private catalog diagnostic")) : original(service, method, path, body));
    await renderPage();
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')?.disabled).toBe(false);
    expect(container.textContent).toContain("Model kataloğuna ulaşılamıyor");
    await choose("Özet modeli", "__automatic__");
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", "/v1/sources/summary-model", { account_id: "", model: "" });
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')?.value).toBe("__automatic__");
  });

  it("shows summary PUT catalog errors and retains the configured selection", async () => {
    summary = { configured: { account_id: "local", model: "qwen:8b" },
      effective: { source: "unavailable", error: "Model kataloğuna ulaşılamıyor" } };
    await renderPage();
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => method === "PUT" && path === "/v1/sources/summary-model"
      ? Promise.reject({ body: JSON.stringify({ error: "Model kataloğuna ulaşılamıyor" }) }) : original(service, method, path, body));
    await choose("Özet modeli", sourceModelKey({ account_id: "cloud", model: "claude-haiku" }));
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')?.value).toBe(sourceModelKey(summary.configured!));
    expect(container.textContent).toContain("Model kataloğuna ulaşılamıyor");
    expect(container.textContent).not.toContain("private");
  });

  it("shows an unavailable Automatic summary without an empty current-model label", async () => {
    summary = { configured: null, effective: { source: "unavailable", error: "Model kataloğuna ulaşılamıyor" } };
    await renderPage();
    expect(container.querySelector<HTMLSelectElement>('[aria-label="Özet modeli"]')?.disabled).toBe(false);
    expect(container.textContent).toContain("Model kataloğuna ulaşılamıyor");
    expect(container.textContent).not.toContain("Şu an:");
  });

  it("shows load errors within each affected row", async () => {
    mocks.apiJson.mockRejectedValue(new Error("unreachable"));
    await renderPage();
    expect(container.textContent).toContain("Ollama modelleri alınamadı.");
    expect(container.textContent).toContain("Özet modelleri alınamadı.");
    expect(container.textContent).toContain("Sıkıştırma modeli ayarı alınamadı.");
    expect(container.querySelectorAll('[role="alert"]')).toHaveLength(3);
  });

  it("adds Arama to the settings sidebar and mounts the page only while open", async () => {
    const change = vi.fn();
    await act(async () => { root.render(<SettingsDialog open section="general" onOpenChange={vi.fn()} onSectionChange={change} />); });
    const search = Array.from(document.querySelectorAll<HTMLButtonElement>('nav[aria-label="Ayarlar"] button')).find((button) => button.textContent === "Arama")!;
    expect(search.querySelector("svg")).not.toBeNull();
    await act(async () => search.click());
    expect(change).toHaveBeenCalledWith("search");
    await act(async () => { root.render(<SettingsDialog open section="search" onOpenChange={vi.fn()} onSectionChange={change} />); });
    expect(document.querySelector('nav [aria-current="page"]')?.textContent).toBe("Arama");
    expect(document.body.textContent).toContain("Kaynak araması");
    const count = mocks.apiJson.mock.calls.length;
    await act(async () => { root.render(<SettingsDialog open={false} section="search" onOpenChange={vi.fn()} onSectionChange={change} />); });
    expect(mocks.apiJson.mock.calls.length).toBe(count);
  });
});
