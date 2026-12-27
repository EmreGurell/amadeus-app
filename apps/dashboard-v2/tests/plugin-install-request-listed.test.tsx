/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { forgetPluginRequests } from "@/lib/plugin-install-request";
import type { TranscriptItem } from "@/lib/transcript";
import type { Agent } from "@/lib/api";
import { toolActivity } from "@/lib/tool-activity";

// H8.2-5b: the card of a plugin the bot picked from a registered list.

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const LIST_SOURCE = "https://github.com/acme/list.git#main";
const input = {
  marketplace_id: "m1", plugin: "pdf-tools", marketplace: "Acme Listesi", marketplace_source: LIST_SOURCE,
  reason: "PDF doldurmak için **gerekli** [link](https://evil.example)",
};
const inspection = {
  inspection_id: "i-1", name: "pdf-tools", description: "PDF", version: "1.0.0", source: "https://github.com/acme/tools.git", commit: "a".repeat(40), trust: "talimat",
  install: [{ kind: "skill", name: "fill", description: "Doldur", path: "skills/fill/SKILL.md", chars: 10, missing_files: [] }],
  skipped: [], warnings: [], sentences: [],
};
const installResult = { plugin: { id: "plg-1", connections: { total: 0 } }, skills_installed: 1, commands_installed: 0, unsynced: 0 };
const summary = { id: "plg-1", name: "pdf-tools", source: "x", active: true, skills: [{ id: "sk-1", name: "fill", kind: "skill", assigned_to: [] }] };

const card = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "a1", kind: "approval", approvalId: "ap-p", tool: "RequestPluginInstall", callId: "toolu_p", input, onceOnly: true, ...extra,
});
const bot = { id: "ada", name: "Ada", brand: "claude", engine: null, disabled: false } as unknown as Agent;

let root: Root;
let container: HTMLDivElement;
let responses: Record<string, () => Promise<unknown>>;
const ok = (body: unknown) => Promise.resolve({ status: 200, body: JSON.stringify(body) });

async function mount(items: TranscriptItem[], options: { env?: string; agent?: Agent } = {}) {
  await act(async () => {
    root.render(<AttachmentEnvContext.Provider value={options.env ?? "local"}><AssistantTurn turn={{ items }}
      assistant={options.agent ? { label: "Ada", agent: options.agent } : { label: "" }}
      sending={false} latest={false} canRetry={false} approvalPending={[]} decideApproval={vi.fn()} /></AttachmentEnvContext.Provider>);
  });
}
const button = (label: string) => [...document.querySelectorAll("button")].find((node) => node.textContent === label) as HTMLButtonElement | undefined;
const click = async (node: Element | undefined) => { await act(async () => { (node as HTMLElement).click(); }); };
const calls = (method: string, path: string) => mocks.invoke.mock.calls.filter(([, args]) => args.method === method && args.path === path);
const answers = () => calls("POST", "/v1/harness/approvals/ap-p/answer");

describe("plugin install request card, from a list", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    forgetPluginRequests();
    responses = {};
    mocks.invoke.mockReset();
    mocks.invoke.mockImplementation((_command: string, args: { method: string; path: string }) => {
      const override = responses[`${args.method} ${args.path}`];
      if (override) return override();
      if (args.path === "/plugins/inspect") return ok(inspection);
      if (args.path === "/plugins/install") return ok(installResult);
      if (args.path === "/plugins/plg-1/summary") return ok(summary);
      return ok({});
    });
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
  });
  afterEach(async () => {
    await act(async () => { root.unmount(); });
    document.body.innerHTML = "";
  });

  it("shows the plugin name, the list and its address with the host picked out, the reason as text, and the list note", async () => {
    await mount([card()]);
    expect(container.querySelectorAll("[data-plugin-request-card]")).toHaveLength(1);
    expect(container.textContent).toContain("Bot bir eklenti kurmak istiyor");
    expect(container.querySelector("[data-plugin-name]")!.textContent).toBe("pdf-tools");
    expect(container.querySelector("[data-plugin-list-name]")!.textContent).toBe("Liste: Acme Listesi");
    expect(container.querySelector("[data-plugin-address]")!.textContent).toBe(LIST_SOURCE);
    expect(container.querySelector("[data-plugin-host]")!.textContent).toBe("github.com");
    expect(container.querySelector("[data-plugin-reason]")!.textContent).toBe(input.reason);
    expect(container.querySelector("[data-plugin-reason] a")).toBeNull();
    expect(container.textContent).toContain("Eklentiyi bot önerdi; kurmadan önce içeriğini göreceksin.");
    expect(container.textContent).not.toContain("Adresi bot önerdi");
    expect(calls("POST", "/plugins/inspect")).toHaveLength(0);
  });

  it("İncele… inspects exactly {marketplace_id, plugin} once, read-only; closing the window leaves the card waiting", async () => {
    let release!: () => void;
    responses["POST /plugins/inspect"] = () => new Promise((resolve) => { release = () => resolve({ status: 200, body: JSON.stringify(inspection) }); });
    await mount([card()]);
    await click(button("İncele…"));
    expect(calls("POST", "/plugins/inspect")).toHaveLength(1);
    expect(calls("POST", "/plugins/inspect")[0]![1].body).toEqual({ marketplace_id: "m1", plugin: "pdf-tools" });
    const fields = [...document.querySelectorAll<HTMLInputElement>("[data-plugin-dialog] input")];
    expect(fields).toHaveLength(1);
    expect(fields[0]!.readOnly).toBe(true);
    expect(fields[0]!.value).toBe("pdf-tools");
    // No address field and no manual İncele button.
    expect(button("İncele")).toBeUndefined();
    await act(async () => { release(); });
    expect(document.querySelector("[data-plugin-dialog]")!.textContent).toContain("pdf-tools");
    expect(calls("POST", "/plugins/inspect")).toHaveLength(1);
    await click([...document.querySelectorAll("[data-plugin-dialog] button")].find((n) => n.textContent === "Vazgeç"));
    expect(document.querySelector("[data-plugin-dialog]")).toBeNull();
    expect(answers()).toHaveLength(0);
    expect(button("İncele…")).toBeTruthy();
  });

  it("a failed review can be retried with the same body; the card keeps waiting", async () => {
    let first = true;
    responses["POST /plugins/inspect"] = () => {
      if (first) { first = false; return Promise.resolve({ status: 500, body: JSON.stringify({ message: "hata" }) }); }
      return ok(inspection);
    };
    await mount([card()]);
    await click(button("İncele…"));
    await click(button("Yeniden dene"));
    expect(calls("POST", "/plugins/inspect").map(([, args]) => args.body)).toEqual([
      { marketplace_id: "m1", plugin: "pdf-tools" }, { marketplace_id: "m1", plugin: "pdf-tools" },
    ]);
    expect(answers()).toHaveLength(0);
  });

  it("Kur installs, adds the skills to the bot and answers installed with the plugin id", async () => {
    await mount([card()], { agent: bot });
    await click(button("İncele…"));
    expect(document.querySelector("[data-add-to-bot]")!.textContent).toContain("Bu bota da ekle (Ada)");
    await click(button("Kur"));
    expect(calls("POST", "/plugins/install")[0]![1].body).toEqual({ inspection_id: "i-1" });
    expect(calls("POST", "/agents/ada/skills/sk-1")).toHaveLength(1);
    expect(answers()).toHaveLength(1);
    expect(answers()[0]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Kuruldu");
  });

  it("when the answer fails, Yeniden dene retries only the answer", async () => {
    responses["POST /v1/harness/approvals/ap-p/answer"] = () => Promise.resolve({ status: 500, body: JSON.stringify({ message: "hata" }) });
    await mount([card()]);
    await click(button("İncele…"));
    await click(button("Kur"));
    await click([...document.querySelectorAll("[data-plugin-dialog] button")].find((n) => n.textContent === "Kapat"));
    await click(button("Yeniden dene"));
    expect(calls("POST", "/plugins/install")).toHaveLength(1);
    expect(answers()).toHaveLength(2);
    expect(answers()[1]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });
  });

  it("Vazgeç answers dismissed", async () => {
    await mount([card()]);
    await click(button("Vazgeç"));
    expect(answers()[0]![1].body).toEqual({ dismissed: true });
    expect(calls("POST", "/plugins/inspect")).toHaveLength(0);
  });

  it("the saved chat summary shows only the plugin name: the list's name is not in the model's own input", async () => {
    const saved: TranscriptItem = {
      id: "t1", kind: "tool", tool: "mcp__amadeus__RequestPluginInstall", callId: "toolu_p", completed: true,
      input: { marketplace_id: "m1", plugin: "pdf-tools", reason: "PDF için" },
      output: JSON.stringify({ status: "installed", name: "pdf-tools", skills: ["fill"], commands: [], assigned_to_this_agent: true, note: "" }),
    };
    await mount([saved]);
    expect(container.querySelectorAll("[data-plugin-request-card]")).toHaveLength(1);
    expect(container.querySelector("[data-plugin-name]")!.textContent).toBe("pdf-tools");
    expect(container.querySelector("[data-plugin-list-name]")).toBeNull();
    expect(container.querySelector("[data-plugin-address]")).toBeNull();
    expect(container.textContent).toContain("Kuruldu: pdf-tools");
    expect(container.querySelector("button")).toBeNull();
  });

  it("a decided card is a read-only summary with the list", async () => {
    await mount([card({ decision: "dismissed" })]);
    expect(container.textContent).toContain("Vazgeçildi");
    expect(container.textContent).toContain("Liste: Acme Listesi");
    expect(container.querySelector("button")).toBeNull();
  });

  it("the listing tool's row says it looked at the plugin lists", () => {
    for (const tool of ["ListAvailablePluginsToInstall", "mcp__amadeus__ListAvailablePluginsToInstall"]) {
      expect(toolActivity({ id: "x", kind: "tool", tool, input: { query: "pdf" } }).label).toBe("Eklenti listelerine baktı");
    }
    expect(toolActivity({ id: "x", kind: "tool", tool: "mcp__other__ListAvailablePluginsToInstall" }).label).toBe("Bağlı aracı kullan");
  });
});
