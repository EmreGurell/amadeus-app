/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { AssistantTurn } from "@/components/app/message-parts";
import { PluginInstallDialog } from "@/components/app/customize/plugin-install-dialog";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { forgetPluginRequests } from "@/lib/plugin-install-request";
import type { TranscriptItem } from "@/lib/transcript";
import type { Agent } from "@/lib/api";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke, Channel: class {} }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const SOURCE = "https://github.com/acme/tools.git#main:plugins/x";
const input = { source: SOURCE, reason: "PDF doldurmak için **gerekli** [link](https://evil.example)" };
const inspection = {
  inspection_id: "i-1", name: "pdf-tools", description: "PDF", version: "1.0.0", source: SOURCE, commit: "a".repeat(40), trust: "talimat",
  install: [{ kind: "skill", name: "fill", description: "Doldur", path: "skills/fill/SKILL.md", chars: 10, missing_files: [] }],
  skipped: [], warnings: [], sentences: [],
};
const installResult = { plugin: { id: "plg-1", connections: { total: 0 } }, skills_installed: 1, commands_installed: 0, unsynced: 0 };
const summary = { id: "plg-1", name: "pdf-tools", source: SOURCE, active: true, skills: [
  { id: "sk-1", name: "fill", kind: "skill", assigned_to: [] }, { id: "sk-2", name: "fill-cmd", kind: "command", assigned_to: [] }] };

const call = (): TranscriptItem => ({ id: "t1", kind: "tool", tool: "mcp__amadeus__RequestPluginInstall", callId: "toolu_p", input });
const card = (extra: Partial<TranscriptItem> = {}): TranscriptItem => ({
  id: "a1", kind: "approval", approvalId: "ap-p", tool: "RequestPluginInstall", callId: "toolu_p", input, onceOnly: true, ...extra,
});
const bot = { id: "ada", name: "Ada", brand: "claude", engine: null, disabled: false } as unknown as Agent;

let root: Root;
let container: HTMLDivElement;
let responses: Record<string, () => Promise<unknown>>;
const ok = (body: unknown) => Promise.resolve({ status: 200, body: JSON.stringify(body) });
const fail = (status: number) => Promise.resolve({ status, body: JSON.stringify({ message: "hata" }) });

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

describe("plugin install request card", () => {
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

  it("shows the title, the whole address with its host picked out, the reason as plain text and the fixed note", async () => {
    await mount([call(), card()]);
    expect(container.querySelectorAll("[data-plugin-request-card]")).toHaveLength(1);
    expect(container.textContent).toContain("Bot bir eklenti kurmak istiyor");
    expect(container.querySelector("[data-plugin-address]")!.textContent).toBe(SOURCE);
    expect(container.querySelector("[data-plugin-host]")!.textContent).toBe("github.com");
    expect(container.textContent).toContain("Botun gerekçesi");
    // Markdown and links stay as typed.
    expect(container.querySelector("[data-plugin-reason]")!.textContent).toBe(input.reason);
    expect(container.querySelector("[data-plugin-reason] a, [data-plugin-reason] strong")).toBeNull();
    expect(container.textContent).toContain("Adresi bot önerdi; kurmadan önce içeriğini göreceksin.");
    expect(button("İncele…")).toBeTruthy();
    expect(button("Vazgeç")).toBeTruthy();
    expect(container.textContent).not.toContain("Sadece bu seferlik");
    // Nothing is fetched before the click.
    expect(calls("POST", "/plugins/inspect")).toHaveLength(0);
    expect(calls("POST", "/plugins/install")).toHaveLength(0);
  });

  it("İncele… opens the window read-only and inspects once; closing the window leaves the card waiting", async () => {
    let release!: () => void;
    responses["POST /plugins/inspect"] = () => new Promise((resolve) => { release = () => resolve({ status: 200, body: JSON.stringify(inspection) }); });
    await mount([card()]);
    await click(button("İncele…"));
    expect(calls("POST", "/plugins/inspect")).toHaveLength(1);
    expect(calls("POST", "/plugins/inspect")[0]![1].body).toEqual({ source: SOURCE });
    const field = document.querySelector<HTMLInputElement>("[data-plugin-dialog] input")!;
    expect(field.readOnly).toBe(true);
    expect(field.value).toBe(SOURCE);
    await act(async () => { release(); });
    expect(document.querySelector("[data-plugin-dialog]")!.textContent).toContain("pdf-tools");
    expect(calls("POST", "/plugins/inspect")).toHaveLength(1);
    await click(button("Vazgeç") === undefined ? undefined : [...document.querySelectorAll("[data-plugin-dialog] button")].find((n) => n.textContent === "Vazgeç"));
    expect(document.querySelector("[data-plugin-dialog]")).toBeNull();
    expect(answers()).toHaveLength(0);
    expect(button("İncele…")).toBeTruthy();
  });

  it("Kur installs through the existing path, adds the skills to the bot (checked by default) and answers installed", async () => {
    await mount([card()], { agent: bot });
    await click(button("İncele…"));
    const box = document.querySelector<HTMLInputElement>("[data-add-to-bot] input")!;
    expect(document.querySelector("[data-add-to-bot]")!.textContent).toContain("Bu bota da ekle (Ada)");
    expect(box.checked).toBe(true);
    await click(button("Kur"));
    expect(calls("POST", "/plugins/install")[0]![1].body).toEqual({ inspection_id: "i-1" });
    // Only the skill, not the command, goes to the bot.
    expect(calls("POST", "/agents/ada/skills/sk-1")).toHaveLength(1);
    expect(calls("POST", "/agents/ada/skills/sk-2")).toHaveLength(0);
    expect(answers()).toHaveLength(1);
    expect(answers()[0]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Kuruldu");
  });

  it("an unchecked box assigns nothing; a chat without a bot has no box", async () => {
    await mount([card()], { agent: bot });
    await click(button("İncele…"));
    await click(document.querySelector("[data-add-to-bot] input")!);
    await click(button("Kur"));
    expect(calls("POST", "/plugins/plg-1/summary")).toHaveLength(0);
    expect(mocks.invoke.mock.calls.filter(([, args]) => args.path.startsWith("/agents/"))).toHaveLength(0);
    expect(answers()[0]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });

    await act(async () => { root.unmount(); });
    document.body.innerHTML = "";
    forgetPluginRequests();
    container = document.createElement("div"); document.body.append(container); root = createRoot(container);
    await mount([card({ approvalId: "ap-p" })]);
    await click(button("İncele…"));
    expect(document.querySelector("[data-add-to-bot]")).toBeNull();
  });

  it("a failed assignment keeps the install, says so, and still answers installed", async () => {
    responses["POST /agents/ada/skills/sk-1"] = () => fail(500);
    await mount([card()], { agent: bot });
    await click(button("İncele…"));
    await click(button("Kur"));
    const text = document.querySelector("[data-plugin-dialog]")!.textContent!;
    expect(text).toContain("Ada adlı bota eklenemedi: fill");
    expect(answers()[0]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });
  });

  it("when the answer fails the card says so and retries only the answer, never the install", async () => {
    let first = true;
    responses["POST /v1/harness/approvals/ap-p/answer"] = () => { if (first) { first = false; return fail(500); } return ok({}); };
    await mount([card()]);
    await click(button("İncele…"));
    await click(button("Kur"));
    expect(container.textContent).toContain("Kuruldu; bota bildirilemedi");
    expect(container.querySelector('[role="alert"]')).not.toBeNull();
    // The way out while the answer cannot get through: the turn must not wait for good.
    expect(button("Bildirmeden kapat")).toBeTruthy();
    await click(button("Yeniden dene"));
    expect(calls("POST", "/plugins/install")).toHaveLength(1);
    expect(calls("POST", "/plugins/inspect")).toHaveLength(1);
    expect(answers()).toHaveLength(2);
    expect(answers()[1]![1].body).toEqual({ installed: { plugin_id: "plg-1" } });
    expect(container.querySelector('[role="status"]')!.textContent).toContain("Kuruldu");
  });

  it("Vazgeç answers dismissed and no install call is made", async () => {
    await mount([card()]);
    await click(button("Vazgeç"));
    expect(answers()[0]![1].body).toEqual({ dismissed: true });
    expect(container.textContent).toContain("Vazgeçildi");
    expect(calls("POST", "/plugins/install")).toHaveLength(0);
    expect(button("Vazgeç")).toBeUndefined();
  });

  it("a card whose answer 404s says the request is gone", async () => {
    responses["POST /v1/harness/approvals/ap-p/answer"] = () => fail(404);
    await mount([card()]);
    await click(button("Vazgeç"));
    expect(container.textContent).toContain("İstek iptal edildi");
  });

  it("a server chat's calls all go to that server", async () => {
    await mount([card()], { env: "srv-1", agent: bot });
    await click(button("İncele…"));
    await click(button("Kur"));
    for (const [, args] of mocks.invoke.mock.calls) expect(args.target).toBe("srv-1");
    expect(mocks.invoke.mock.calls.length).toBeGreaterThan(3);
  });

  it("a decided card is a read-only summary; so is the saved tool item", async () => {
    await mount([call(), card({ decision: "installed" })]);
    expect(container.querySelectorAll("[data-plugin-request-card]")).toHaveLength(1);
    expect(container.textContent).toContain("Kuruldu");
    expect(container.querySelector("button")).toBeNull();

    await mount([{ ...call(), completed: true, output: JSON.stringify({ status: "already_installed", name: "pdf-tools", active: true, note: "" }) }]);
    expect(container.querySelectorAll("[data-plugin-request-card]")).toHaveLength(1);
    expect(container.textContent).toContain("Zaten kurulu: pdf-tools");
    expect(container.textContent).toContain(SOURCE);
    expect(container.querySelector("button")).toBeNull();

    await mount([{ ...call(), completed: true, output: JSON.stringify({ status: "declined", note: "x" }) }]);
    expect(container.textContent).toContain("Vazgeçildi");
  });

  it("the window as the Skills page opens it is unchanged: empty editable address, nothing inspected, no bot box", async () => {
    await act(async () => { root.render(<PluginInstallDialog onInstalled={async () => {}} onOpenChange={() => {}} open />); });
    const field = document.querySelector<HTMLInputElement>("[data-plugin-dialog] input")!;
    expect(field.readOnly).toBe(false);
    expect(field.value).toBe("");
    expect(calls("POST", "/plugins/inspect")).toHaveLength(0);
    expect(document.querySelector("[data-add-to-bot]")).toBeNull();
    expect(button("İncele")).toBeTruthy();
  });
});
