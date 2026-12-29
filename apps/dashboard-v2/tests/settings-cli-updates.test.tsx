import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CliUpdatesSection } from "@/components/app/settings-cli-updates";
import { forgetBrandModelCatalogs, readModelCatalog } from "@/components/app/model-picker";
import { resetSeenCliUpdates } from "@/hooks/use-cli-updates";
import type { CliToolStatus, CliUpdatesResponse } from "@/lib/cli-updates";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

const tool = (extra: Partial<CliToolStatus>): CliToolStatus => ({
  tool: "codex", package: "@openai/codex", managed: true, installed_version: "0.160.1", state: "up_to_date", ...extra,
});
const respond = (tools: CliToolStatus[], enabled = true): CliUpdatesResponse => ({ enabled, tools });

describe("Settings → Claude ve Codex sürümleri", () => {
  let root: Root;
  let container: HTMLDivElement;
  let current: CliUpdatesResponse;
  let onCheck: () => CliUpdatesResponse | Promise<CliUpdatesResponse>;

  const render = async () => { await act(async () => { root.render(<CliUpdatesSection />); }); };
  const status = (name: string) => container.querySelector(`[data-cli-tool="${name}"] [data-cli-status]`)?.textContent;
  const checkButton = () => [...container.querySelectorAll("button")].find((b) => /denet/i.test(b.textContent ?? ""));

  beforeEach(() => {
    resetSeenCliUpdates();
    current = respond([tool({}), tool({ tool: "claude", package: "@anthropic-ai/claude-code", installed_version: "2.0.0" })]);
    onCheck = () => current;
    mocks.apiJson.mockReset().mockImplementation(async (_service: string, method: string, path: string) => {
      if (method === "GET" && path === "/v1/cli-updates") return structuredClone(current);
      if (method === "POST" && path === "/v1/cli-updates/check") return structuredClone(await onCheck());
      throw new Error(`unexpected ${method} ${path}`);
    });
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });
  afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

  it("shows the title, description, both tools with their versions", async () => {
    await render();
    expect(container.textContent).toContain("Claude ve Codex sürümleri");
    expect(container.textContent).toContain("Claude ve Codex programları kendiliğinden güncellenir; yeni modeller bununla gelir.");
    expect(container.querySelector('[data-cli-tool="codex"]')?.textContent).toContain("Codex CLI");
    expect(container.querySelector('[data-cli-tool="codex"]')?.textContent).toContain("0.160.1");
    expect(container.querySelector('[data-cli-tool="claude"]')?.textContent).toContain("Claude Code");
  });

  it("renews a copy that does not update itself when asked", async () => {
    current = respond([tool({}), tool({ tool: "claude", managed: false, state: "unmanaged", can_install: true, installed_version: "2.1.55" })]);
    mocks.apiJson.mockImplementation(async (_service: string, method: string, path: string, body?: unknown) => {
      if (method === "POST" && path === "/v1/cli-updates/install") {
        expect(body).toEqual({ tool: "claude" });
        return respond([tool({}), tool({ tool: "claude", managed: false, state: "up_to_date", can_install: true, installed_version: "2.1.358" })]);
      }
      return structuredClone(current);
    });
    await render();
    const row = () => container.querySelector('[data-cli-tool="claude"]')!;
    expect(container.querySelector('[data-cli-tool="codex"] button')).toBeNull();
    expect(row().textContent).toContain("2.1.55");
    await act(async () => { row().querySelector("button")!.click(); });
    expect(row().textContent).toContain("2.1.358"); expect(status("claude")).toBe("Güncel");
  });

  it("words every state", async () => {
    current = respond([
      tool({ state: "waiting", latest_version: "0.177.1" }),
      tool({ tool: "claude", state: "busy", latest_version: "2.1.0" }),
    ]);
    await render();
    expect(status("codex")).toBe("0.177.1 bekleniyor (yayımlandıktan 24 saat sonra kurulur)");
    expect(status("claude")).toBe("2.1.0 hazır, süren iş bitince kurulacak");
    current = respond([tool({ state: "up_to_date" }), tool({ tool: "claude", state: "unmanaged", managed: false })]);
    await act(async () => { checkButton()!.click(); });
    expect(status("codex")).toBe("Güncel");
    expect(status("claude")).toBe("Bu kurulum Amadeus tarafından güncellenmiyor");
    current = respond([tool({ state: "error", reason: "npm bulunamadı" }), tool({ tool: "claude", state: "error" })]);
    await act(async () => { checkButton()!.click(); });
    expect(status("codex")).toBe("Güncellenemedi: npm bulunamadı");
    expect(status("claude")).toBe("Güncellenemedi");
  });

  it("disables the button and says so while a check runs", async () => {
    await render();
    expect(checkButton()?.textContent).toBe("Şimdi denetle");
    let finish!: (value: CliUpdatesResponse) => void;
    onCheck = () => new Promise<CliUpdatesResponse>((resolve) => { finish = resolve; });
    await act(async () => { checkButton()!.click(); });
    expect(checkButton()?.textContent).toBe("Denetleniyor…");
    expect(checkButton()?.disabled).toBe(true);
    const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST").length;
    await act(async () => { checkButton()!.click(); });
    expect(posts()).toBe(1);
    await act(async () => { finish(current); });
    expect(checkButton()?.textContent).toBe("Şimdi denetle");
    expect(checkButton()?.disabled).toBe(false);
  });

  it("keeps the rows and shows the message when a check fails", async () => {
    await render();
    onCheck = () => { throw new Error("gateway kapalı"); };
    await act(async () => { checkButton()!.click(); });
    expect(container.textContent).toContain("gateway kapalı");
    expect(status("codex")).toBe("Güncel");
    expect(checkButton()?.disabled).toBe(false);
  });

  it("shows one line instead of the section when auto update is off", async () => {
    current = respond([], false);
    await render();
    expect(container.textContent).toContain("Otomatik güncelleme kapalı.");
    expect(checkButton()).toBeUndefined();
  });

  it("renders nothing for a gateway without the endpoint", async () => {
    mocks.apiJson.mockReset().mockRejectedValue(Object.assign(new Error("not found"), { status: 404 }));
    await render();
    expect(container.textContent).toBe("");
  });

  it("forgets a brand's cached model lists when its updated_at moves, once", async () => {
    const forgetSpy = vi.fn();
    const { onBrandCatalogStale } = await import("@/lib/brand-catalog-events");
    const off = onBrandCatalogStale(forgetSpy);
    try {
      current = respond([tool({ updated_at: "2026-12-12T10:00:00Z", updated_from: "0.160.1" })]);
      await render();
      expect(forgetSpy).toHaveBeenCalledTimes(1);
      expect(forgetSpy).toHaveBeenCalledWith("codex");
      await act(async () => { checkButton()!.click(); });
      expect(forgetSpy).toHaveBeenCalledTimes(1);
      current = respond([tool({ updated_at: "2026-12-12T18:00:00Z", updated_from: "0.177.1" })]);
      await act(async () => { checkButton()!.click(); });
      expect(forgetSpy).toHaveBeenCalledTimes(2);
    } finally { off(); }
  });
});

describe("model catalog cache after a CLI update", () => {
  it("drops only that brand's lists on this computer", async () => {
    const { fetchModelCatalog } = await import("@/components/app/model-picker");
    mocks.apiJson.mockReset().mockImplementation(async (_s: string, _m: string, path: string) => {
      const brand = new URLSearchParams(path.split("?")[1]).get("brand");
      return { account_id: `${brand}-1`, models: [] };
    });
    await fetchModelCatalog("codex", "codex-1");
    await fetchModelCatalog("claude", "claude-1");
    await fetchModelCatalog("codex", "codex-1", "server-a");
    expect(readModelCatalog("codex", "codex-1")).not.toBeNull();
    forgetBrandModelCatalogs("codex");
    expect(readModelCatalog("codex", "codex-1")).toBeNull();
    expect(readModelCatalog("claude", "claude-1")).not.toBeNull();
    expect(readModelCatalog("codex", "codex-1", "server-a")).not.toBeNull();
  });

  it("is reached through the stale-brand event", async () => {
    const { fetchModelCatalog } = await import("@/components/app/model-picker");
    const { markBrandCatalogStale } = await import("@/lib/brand-catalog-events");
    mocks.apiJson.mockReset().mockResolvedValue({ account_id: "codex-2", models: [] });
    await fetchModelCatalog("codex", "codex-2");
    expect(readModelCatalog("codex", "codex-2")).not.toBeNull();
    markBrandCatalogStale("codex");
    expect(readModelCatalog("codex", "codex-2")).toBeNull();
  });
});
