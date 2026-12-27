import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SkillDialog } from "@/components/app/customize/skill-dialog";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));

const result = {
  ref: "a".repeat(40),
  candidates: [{ type: "prompt", name: "Slow skill", description: "Found after waiting", source_path: "skills/slow/SKILL.md", content: "# slow", connection: null, existing_skill_id: null }],
};

function button(label: string) {
  const found = [...document.querySelectorAll<HTMLButtonElement>("button")].find((item) => item.textContent === label);
  if (!found) throw new Error(`Button not found: ${label}`);
  return found;
}

function setInput(input: HTMLInputElement, value: string) {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

describe("SkillDialog GitHub scan", () => {
  let root: Root;
  let container: HTMLDivElement;
  const onOpenChange = vi.fn();
  const onSaved = vi.fn(async () => {});

  beforeEach(() => {
    vi.useFakeTimers();
    mocks.invoke.mockReset();
    onOpenChange.mockReset();
    onSaved.mockClear();
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    document.body.innerHTML = "";
    vi.clearAllTimers();
    vi.useRealTimers();
  });

  async function render(open = true) {
    await act(async () => { root.render(<SkillDialog open={open} onOpenChange={onOpenChange} onSaved={onSaved} />); });
  }

  async function startScan() {
    await act(async () => button("GitHub'dan").click());
    await act(async () => setInput(document.querySelector<HTMLInputElement>('input[placeholder="https://github.com/owner/repo"]')!, "example/skills"));
    await act(async () => button("Tara").click());
  }

  it("allows a detect taking more than 15 seconds and imports the result at its resolved commit", async () => {
    mocks.invoke.mockImplementation((_command: string, args: { timeoutMs?: number; path: string }) => {
      if (args.path === "/skills") return Promise.resolve({ status: 201, body: JSON.stringify({ id: "saved" }) });
      return new Promise((resolve, reject) => {
        const timeout = setTimeout(() => reject("İstek zaman aşımına uğradı"), args.timeoutMs ?? 15_000);
        setTimeout(() => { clearTimeout(timeout); resolve({ status: 200, body: JSON.stringify(result) }); }, 27_000);
      });
    });
    await render();
    await startScan();
    expect(mocks.invoke).toHaveBeenCalledWith("api_request", expect.objectContaining({
      path: "/skills/github/detect", timeoutMs: 300_000, body: { repo_url: "https://github.com/example/skills" },
    }));
    expect(document.querySelector('[role="status"]')?.textContent).toContain("Büyük repolar bir iki dakika sürebilir");
    await act(async () => { await vi.advanceTimersByTimeAsync(16_000); });
    expect(document.querySelector('[role="alert"]')).toBeNull();
    expect(button("Tara").disabled).toBe(true);
    await act(async () => { await vi.advanceTimersByTimeAsync(11_000); });
    expect(document.body.textContent).toContain("1 skill bulundu");
    expect(document.body.textContent).toContain("Slow skill");
    expect(document.querySelector('[role="status"]')).toBeNull();
    await act(async () => button("1 skill ekle").click());
    expect(mocks.invoke).toHaveBeenLastCalledWith("api_request", expect.objectContaining({
      path: "/skills", body: expect.objectContaining({ ref: result.ref, source_path: "skills/slow/SKILL.md", content: "# slow" }),
    }));
    expect(onSaved).toHaveBeenCalledTimes(1);
  });

  it.each(["İstek zaman aşımına uğradı", "backend'e ulaşılamadı: operation timed out"])("shows an honest timeout message for %s", async (failure) => {
    mocks.invoke.mockRejectedValue(failure);
    await render();
    await startScan();
    const message = document.querySelector('[role="alert"]')?.textContent;
    expect(message).toContain("Tarama zaman aşımına uğradı");
    expect(message).not.toContain("ulaşılamadı");
    expect(button("Tara").disabled).toBe(false);
  });

  it("distinguishes a refused backend connection", async () => {
    mocks.invoke.mockRejectedValue("backend'e ulaşılamadı: connection refused");
    await render();
    await startScan();
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("Amadeus servisine ulaşılamadı");
  });

  it.each(["Repo clone: Repo bulunamadı veya private repo için git erişimi yok.", "AI sınıflandırması zaman aşımına uğradı (120 sn)."])("preserves the backend's explanation: %s", async (message) => {
    mocks.invoke.mockResolvedValue({ status: 400, body: JSON.stringify({ message }) });
    await render();
    await startScan();
    expect(document.querySelector('[role="alert"]')?.textContent).toBe(message);
  });

  it("ignores an old scan after external close/reopen and does not leave the dialog busy", async () => {
    let finish!: (response: unknown) => void;
    mocks.invoke.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    await render();
    await startScan();
    await act(async () => document.querySelector<HTMLButtonElement>('[aria-label="Dialog\'u kapat"]')!.click());
    expect(onOpenChange).not.toHaveBeenCalled(); // existing busy-close behavior
    await render(false);
    await render();
    await act(async () => button("GitHub'dan").click());
    await act(async () => setInput(document.querySelector<HTMLInputElement>('input[placeholder="https://github.com/owner/repo"]')!, "example/another"));
    expect(button("Tara").disabled).toBe(false);
    await act(async () => finish({ status: 200, body: JSON.stringify(result) }));
    expect(document.body.textContent).not.toContain("Slow skill");
    expect(document.querySelector('[role="status"]')).toBeNull();
    expect(button("Tara").disabled).toBe(false);
  });
});
