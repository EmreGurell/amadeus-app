import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CompactionModelRow } from "@/components/app/settings-compaction";
import { COMPACTION_MAIN, COMPACTION_PATH, parseWindow, type CompactionModelState } from "@/hooks/use-compaction-model";
import { sourceModelKey } from "@/hooks/use-search-settings";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

const accounts = [
  { id: "local", brand: "ollama", model: "qwen3:8b", leaves_machine: false },
  { id: "cloud", brand: "openrouter", leaves_machine: true },
];
const unset: CompactionModelState = { available: true, configured: null, status: "unset", accounts };

describe("Settings → Sıkıştırma modeli", () => {
  let root: Root;
  let container: HTMLDivElement;
  let state: CompactionModelState;

  beforeEach(() => {
    state = structuredClone(unset);
    mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string, path: string, body?: { account_id: string; model: string; context_window?: number }) => {
      if (path === COMPACTION_PATH) {
        if (method === "PUT" && body) {
          if (!body.model) state = structuredClone(unset);
          else {
            const cloud = body.account_id === "cloud";
            const window = body.context_window ?? (cloud ? 400_000 : undefined);
            state = {
              ...unset, configured: body, leaves_machine: cloud,
              status: window ? "ready" : "unusable",
              ...(window ? { context_window: window, window_source: body.context_window ? "setting" : "model" } : {}),
              ...(window ? {} : { problem: "Modelin bağlam penceresi bilinmiyor; pencereyi girin. Girilmezse sıkıştırma ana modelle yapılır." }),
            };
          }
        }
        return structuredClone(state);
      }
      if (path.startsWith("/v1/models?")) {
        const account = new URLSearchParams(path.split("?")[1]).get("account_id");
        if (account === "local") return { account_id: account, models: [{ id: "qwen3:8b", capabilities: ["completion"] }, { id: "bge-m3", capabilities: ["embedding"] }] };
        if (account === "cloud") throw new Error("catalog offline");
      }
      throw new Error(`unexpected endpoint ${path}`);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => {
    await act(async () => root.unmount());
    document.body.innerHTML = "";
  });

  const select = () => container.querySelector<HTMLSelectElement>('select[aria-label="Sıkıştırma modeli"]')!;
  const windowInput = () => container.querySelector<HTMLInputElement>('input[aria-label="Sıkıştırma modelinin bağlam penceresi"]');
  async function render() { await act(async () => { root.render(<CompactionModelRow />); }); }
  async function choose(value: string) {
    await act(async () => { select().value = value; select().dispatchEvent(new Event("change", { bubbles: true })); });
  }

  it("defaults to the chat's own model and says where it applies", async () => {
    await render();
    expect(select().value).toBe(COMPACTION_MAIN);
    expect(container.textContent).toContain("Ana modeli kullan");
    expect(container.textContent).toContain("Claude ve Codex sohbetlerinde geçerli değildir");
    // The catalog's chat models only; an account whose catalog fails offers nothing it does not name.
    const options = Array.from(select().options).map((option) => option.textContent);
    expect(options).toEqual(["Ana modeli kullan", "qwen3:8b · local"]);
    expect(windowInput()).toBeNull();
    expect(container.querySelector("[data-compaction-cloud]")).toBeNull();
  });

  it("saves a local model, asks for its window and stores the window", async () => {
    await render();
    await choose(sourceModelKey({ account_id: "local", model: "qwen3:8b" }));
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", COMPACTION_PATH, { account_id: "local", model: "qwen3:8b" });
    expect(container.textContent).toContain("Pencere bilinmiyorsa girilmesi gerekir; girilmezse ana model kullanılır.");
    expect(container.textContent).toContain("Modelin bağlam penceresi bilinmiyor");
    expect(container.querySelector("[data-compaction-cloud]")).toBeNull();
    await act(async () => {
      const input = windowInput()!;
      const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setter.call(input, "32 768");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { windowInput()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })); });
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", COMPACTION_PATH, { account_id: "local", model: "qwen3:8b", context_window: 32768 });
    expect(container.textContent).toContain("Hazır");
    expect(windowInput()!.value).toBe("32768");
  });

  it("warns that a cloud account gets the whole conversation", async () => {
    state = { ...unset, configured: { account_id: "cloud", model: "openai/gpt-5" }, status: "ready", context_window: 400_000, window_source: "model", leaves_machine: true };
    await render();
    expect(container.querySelector("[data-compaction-cloud]")?.textContent).toContain("konuşmanın tamamı (sistem talimatı ve bellek dahil) bu sağlayıcıya gider");
    // Not in the catalog any more: still shown, not selectable.
    const current = Array.from(select().options).find((option) => option.value === select().value);
    expect(current?.textContent).toBe("openai/gpt-5 · cloud");
    expect(current?.disabled).toBe(true);
    expect(windowInput()?.placeholder).toBe("Model bilgisi: 400K");
  });

  it("goes back to the chat's own model with an empty pair", async () => {
    state = { ...unset, configured: { account_id: "local", model: "qwen3:8b", context_window: 32768 }, status: "ready", context_window: 32768, window_source: "setting" };
    await render();
    expect(windowInput()?.value).toBe("32768");
    await choose(COMPACTION_MAIN);
    expect(mocks.apiJson).toHaveBeenCalledWith("gateway", "PUT", COMPACTION_PATH, { account_id: "", model: "" });
    expect(select().value).toBe(COMPACTION_MAIN);
    expect(windowInput()).toBeNull();
  });

  it("rolls a refused save back and shows the gateway's message", async () => {
    await render();
    const original = mocks.apiJson.getMockImplementation()!;
    mocks.apiJson.mockImplementation((service, method, path, body) => method === "PUT"
      ? Promise.reject({ body: JSON.stringify({ error: "Bu hesap native döngüyle kullanılamıyor." }) })
      : original(service, method, path, body));
    await choose(sourceModelKey({ account_id: "local", model: "qwen3:8b" }));
    expect(select().value).toBe(COMPACTION_MAIN);
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bu hesap native döngüyle kullanılamıyor.");
  });

  it("refuses a window that is not a number without asking the gateway", async () => {
    state = { ...unset, configured: { account_id: "local", model: "qwen3:8b" }, status: "unusable" };
    await render();
    const puts = () => mocks.apiJson.mock.calls.filter(([, method]) => method === "PUT").length;
    await act(async () => {
      const input = windowInput()!;
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "çok");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { windowInput()!.dispatchEvent(new FocusEvent("focusout", { bubbles: true })); });
    expect(puts()).toBe(0);
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Bağlam penceresi bir tam sayı olmalı (token).");
  });

  it("shows a load failure in its own row", async () => {
    mocks.apiJson.mockRejectedValue(new Error("offline"));
    await render();
    expect(container.querySelector('[role="alert"]')?.textContent).toBe("Sıkıştırma modeli ayarı alınamadı.");
    expect(select().disabled).toBe(true);
  });
});

describe("parseWindow", () => {
  it("reads whole numbers with separators, empty as none, anything else as invalid", () => {
    expect(parseWindow("")).toBeUndefined();
    expect(parseWindow(" 32.768 ")).toBe(32768);
    expect(parseWindow("128_000")).toBe(128000);
    expect(parseWindow("12k")).toBeNull();
    expect(parseWindow("-5")).toBeNull();
  });
});
