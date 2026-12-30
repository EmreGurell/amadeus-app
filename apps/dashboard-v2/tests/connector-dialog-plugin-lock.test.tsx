import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ConnectorDialog } from "@/components/app/customize/connector-dialog";
import type { DashboardSkill } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({
  apiJson: mocks.apiJson,
  ApiError: class extends Error {
    body = "";
  },
}));

const SKILL: DashboardSkill = {
  id: "s1", name: "demo:local", description: "d", type: "mcp", source: "authored", repo_url: null, ref: null, source_path: "mcp:local",
  tags: [], content: null, gateway_synced: true, cleanup_failed: false, active: true, created_at: "", updated_at: "", assigned_agent_count: 0,
  plugin_id: "demo-abc123",
  connection: { transport: "stdio", command: "npx", args: ["-y", "pkg@1.0.0"], env: { API_KEY: "$SECRET:API_KEY" } },
};

const flush = () => act(async () => { await Promise.resolve(); });
const field = (label: string) => document.body.querySelector<HTMLInputElement | HTMLTextAreaElement>(`[aria-label="${label}"]`);

describe("connector dialog on a plugin connection", () => {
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

  const open = async (skill: DashboardSkill) => {
    act(() => root.render(<ConnectorDialog onOpenChange={() => {}} onSaved={async () => {}} open skill={skill} />));
    await flush();
  };

  it("shows command, arguments and variable names read only, and says why", async () => {
    await open(SKILL);
    expect(document.body.textContent).toContain("komut, argümanlar ve adres değiştirilemez");
    const inputs = [...document.body.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>("input, textarea")];
    expect(inputs.find((el) => el.value === "npx")?.readOnly).toBe(true);
    expect(inputs.find((el) => el.value.includes("pkg@1.0.0"))?.readOnly).toBe(true);
    expect(field("Ortam değişkeni 1 anahtarı")?.readOnly).toBe(true);
    expect(field("Ortam değişkeni 1 değeri")?.readOnly).toBe(false);
    expect(document.body.textContent).not.toContain("Değişken ekle");
    expect(document.body.querySelector<HTMLButtonElement>('[aria-label="Ortam değişkeni 1 satırını kaldır"]')?.disabled).toBe(true);
    expect([...document.body.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].every((b) => b.disabled)).toBe(true);
  });

  it("leaves an ordinary connection editable", async () => {
    await open({ ...SKILL, plugin_id: null });
    expect(document.body.textContent).not.toContain("komut, argümanlar ve adres değiştirilemez");
    expect(document.body.textContent).toContain("Değişken ekle");
    const inputs = [...document.body.querySelectorAll<HTMLInputElement>("input")];
    expect(inputs.find((el) => el.value === "npx")?.readOnly).toBe(false);
  });

  it("sends the choice for chats with no bot only when it changed", async () => {
    const submit = () => act(async () => { document.body.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    const box = () => document.body.querySelector<HTMLInputElement>("[data-botless]")!;
    await open({ ...SKILL, botless: true });
    expect(box().checked).toBe(true);
    await submit();
    expect(mocks.apiJson.mock.calls.at(-1)![3]).not.toHaveProperty("botless");
    await act(async () => box().click());
    await submit();
    expect(mocks.apiJson.mock.calls.at(-1)![3]).toMatchObject({ botless: false });
  });

  it("shows the server's refusal when a save is turned down", async () => {
    mocks.apiJson.mockRejectedValue(new Error("Eklentiden gelen bağlantının komutu değiştirilemez; kaldırıp yeniden ekle."));
    await open(SKILL);
    const form = document.body.querySelector("form")!;
    await act(async () => { form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    await flush();
    expect(document.body.querySelector('[role="alert"]')?.textContent).toContain("kaldırıp yeniden ekle");
  });
});
