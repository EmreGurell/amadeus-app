import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { CustomizePage } from "@/components/app/customize/customize-page";
import { AgentEditorPage } from "@/components/app/customize/agent-editor-page";
import { BotEnvironment } from "@/components/app/customize/bot-environment";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { agentFormFrom } from "@/components/app/customize/agent-dialog-types";
import { saveAgentWithSkills } from "@/components/app/customize/agent-save-flow";
import { useAgentsAdmin } from "@/hooks/use-agents-admin";
import { deleteAgentAvatar, putAgentAvatar } from "@/lib/api";
import { seedBotChatDraft } from "@/lib/bot-chat";
import { readWorkspaceDraft, clearAllWorkspaceDrafts } from "@/lib/chat-workspace";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), signedIn: true }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@/lib/connection-client", async () => ({
  ...await vi.importActual<typeof import("@/lib/connection-client")>("@/lib/connection-client"),
  useServers: () => ({ list: { default_env: "local", servers: [{ id: "remote", name: "Test sunucu", signed_in: mocks.signedIn }] }, error: false }),
}));
vi.mock("@/components/app/confirm-dialog", async () => ({
  ...await vi.importActual<typeof import("@/components/app/confirm-dialog")>("@/components/app/confirm-dialog"),
  useConfirm: () => async () => true,
}));
vi.mock("@/lib/avatar-render", () => ({ renderAvatarUpload: async () => ({ image: { mime: "image/png", base64: "AA" }, source: null }) }));

const agentRow = (id: string) => ({
  id, name: id.toUpperCase(), persona: "Kendi işini yapar.", task: "Görev", brand: "claude", engine: null, disabled: false, model: null, account_id: null,
  skill_ids: [], extra_args: [], allow_local_fallback: false, approval_mode: "ask", delegation_enabled: false, delegation_allowed_agents: [],
  memory_read_scopes: [], memory_write_policy: null, memory_isolated: false, secret_ids: [], filesystem_access: null, workspace_mode: null,
  agent_type: null, delegation_max_depth: null, timeout_seconds: null, max_turns: null, gateway_synced: true,
});
const providers = [{ id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" }];

let root: Root, host: HTMLDivElement;
let localAgents: Promise<unknown[]>;
const sent: Array<{ method: string; path: string; body?: unknown; target?: string }> = [];
const commands = () => mocks.invoke.mock.calls.map((call) => call[0] as string);
const to = (path: string, method?: string) => sent.filter((call) => call.path === path && (method === undefined || call.method === method));

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.signedIn = true;
  sent.length = 0;
  localAgents = Promise.resolve([agentRow("local-bot")]);
  mocks.invoke.mockReset().mockImplementation(async (command: string, args: Record<string, unknown>) => {
    if (command === "avatar_storage_available") return true;
    if (command === "avatar_library_list") return [];
    if (command !== "api_request") return null;
    const call = { method: args.method as string, path: args.path as string, body: args.body, target: args.target as string | undefined };
    sent.push(call);
    const answer = async (): Promise<unknown> => {
      if (call.path === "/agents" && call.method === "GET") return call.target ? [agentRow("remote-bot")] : localAgents;
      if (call.path === "/agents" && call.method === "POST") return agentRow((call.body as { id: string }).id);
      if (call.path === "/skills") return [];
      if (call.path === "/accounts/providers") return { providers };
      if (call.path === "/accounts") return [];
      if (call.path.startsWith("/v1/vault/scopes")) return { scopes: [] };
      if (call.path.startsWith("/v1/harness/allowlist")) return { entries: [] };
      if (call.method === "PUT" && call.path === "/agents/remote-bot") return agentRow("remote-bot");
      return {};
    };
    return { status: 200, body: JSON.stringify(await answer()) };
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); clearAllWorkspaceDrafts(); });

async function settle() { await act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); }); }
async function click(el: Element | null | undefined) { await act(async () => { (el as HTMLElement).click(); }); await settle(); }
const button = (text: string) => Array.from(host.querySelectorAll("button")).find((item) => item.textContent === text);

describe("bot list environment", () => {
  const props = () => ({ onTabChange: vi.fn(), onAgentRoute: vi.fn(), onAgentLeave: vi.fn(), onTalk: vi.fn(), onAgentDirtyChange: vi.fn() });
  async function mountList(handlers = props()) {
    await act(async () => root.render(<CustomizePage tab="agents" {...handlers} />));
    await settle();
    return handlers;
  }
  async function chooseEnvironment(env: string) {
    const select = host.querySelector('select[aria-label="Bot ortamı"]') as HTMLSelectElement;
    await act(async () => { select.value = env; select.dispatchEvent(new Event("change", { bubbles: true })); });
    await settle();
  }

  it("lists the bots and skills of the chosen server and carries the server into talk and profile", async () => {
    const handlers = await mountList();
    expect(host.querySelector('[data-bot-card="local-bot"]')).not.toBeNull();
    expect(sent.filter((call) => call.path === "/agents" || call.path === "/skills").every((call) => call.target === undefined)).toBe(true);

    sent.length = 0;
    await chooseEnvironment("remote");
    expect(host.querySelector('[data-bot-card="remote-bot"]')).not.toBeNull();
    expect(host.querySelector('[data-bot-card="local-bot"]')).toBeNull();
    expect(to("/agents", "GET").length).toBeGreaterThan(0);
    expect(to("/agents", "GET").every((call) => call.target === "remote")).toBe(true);
    expect(to("/skills").every((call) => call.target === "remote")).toBe(true);

    const card = host.querySelector('[data-bot-card="remote-bot"]')!;
    await click(Array.from(card.querySelectorAll("button")).find((item) => item.textContent === "Konuş"));
    expect(handlers.onTalk).toHaveBeenCalledWith("remote-bot", undefined, "remote");
    await click(card);
    expect(handlers.onAgentRoute).toHaveBeenCalledWith({ mode: "profile", id: "remote-bot", env: "remote" });
  });

  it("does not let a late answer of this computer appear in the server's list", async () => {
    let release!: (rows: unknown[]) => void;
    localAgents = new Promise((resolve) => { release = resolve; });
    await mountList();
    await chooseEnvironment("remote");
    expect(host.querySelector('[data-bot-card="remote-bot"]')).not.toBeNull();
    await act(async () => { release([agentRow("late-local-bot")]); });
    await settle();
    expect(host.querySelector('[data-bot-card="late-local-bot"]')).toBeNull();
    expect(host.querySelector('[data-bot-card="remote-bot"]')).not.toBeNull();
  });

  it("says so and sends nothing when the chosen server is signed out", async () => {
    await mountList();
    await chooseEnvironment("remote");
    mocks.signedIn = false;
    await act(async () => root.render(<CustomizePage tab="agents" onTabChange={vi.fn()} onAgentRoute={vi.fn()} onAgentLeave={vi.fn()} onTalk={vi.fn()} onAgentDirtyChange={vi.fn()} />));
    await settle();
    expect(host.textContent).toContain("Bu sunucu kayıtlı değil ya da girişi kapalı");
    expect(host.querySelector("[data-bot-card]")).toBeNull();
  });

  it("keeps the server of the route when a bot's page is open", async () => {
    const handlers = props();
    await act(async () => root.render(<CustomizePage tab="agents" editor={{ mode: "profile", id: "remote-bot", env: "remote" }} {...handlers} />));
    await settle();
    expect(host.querySelector('[data-bot-profile="remote-bot"]')).not.toBeNull();
    expect(to("/agents", "GET").every((call) => call.target === "remote")).toBe(true);
    await click(button("Ayarlar"));
    expect(handlers.onAgentRoute).toHaveBeenCalledWith({ mode: "edit", id: "remote-bot", from: "profile", env: "remote" });
    await click(button("Konuş"));
    expect(handlers.onTalk).toHaveBeenCalledWith("remote-bot", undefined, "remote");
  });
});

describe("bots saved to the chosen environment", () => {
  it("sends the bot and its skill assignments to the server, and to this computer without a target", async () => {
    const form = { ...agentFormFrom(), id: "yeni-bot", name: "Yeni", persona: "p", task: "t", brand: "claude", skillIds: ["gmail"] };
    await saveAgentWithSkills({ target: undefined, form, originalSkillIds: [], env: "remote" });
    expect(to("/agents", "POST")).toHaveLength(1);
    expect(to("/agents", "POST")[0].target).toBe("remote");
    expect(to("/agents/yeni-bot/skills/gmail", "POST")[0].target).toBe("remote");

    sent.length = 0;
    await saveAgentWithSkills({ target: undefined, form, originalSkillIds: [] });
    expect(to("/agents", "POST")[0].target).toBeUndefined();
    expect(to("/agents/yeni-bot/skills/gmail", "POST")[0].target).toBeUndefined();
  });

  it("enables, disables and removes a bot on the server it is on", async () => {
    let admin!: ReturnType<typeof useAgentsAdmin>;
    function Probe() { admin = useAgentsAdmin("remote"); return null; }
    await act(async () => root.render(<Probe />));
    await settle();
    const row = admin.agents[0];
    await act(async () => { await admin.setDisabled(row, true); });
    await act(async () => { await admin.remove(row); });
    expect(to("/agents/remote-bot", "PUT")[0]).toMatchObject({ target: "remote", body: { disabled: true } });
    expect(to("/agents/remote-bot", "DELETE")[0].target).toBe("remote");
  });
});

describe("bot editor on a server", () => {
  function Remote({ children }: { children: ReactNode }) { return <BotEnvironment.Provider value={{ env: "remote", available: true }}>{children}</BotEnvironment.Provider>; }
  async function mountEditor(onNavigateToList = vi.fn()) {
    await act(async () => root.render(<Remote><AgentEditorPage editor={{ mode: "edit", id: "remote-bot", env: "remote" }} onDirtyChange={vi.fn()} onNavigateToList={onNavigateToList} /></Remote>));
    await settle();
    return onNavigateToList;
  }
  const tab = (name: string) => Array.from(host.querySelectorAll('[role="tab"]')).find((item) => item.textContent === name);

  it("sends every request of its steps to the server and never reads this computer's avatar", async () => {
    await mountEditor();
    await click(tab("İzinler"));
    await click(tab("Avatar"));
    expect(sent.length).toBeGreaterThan(0);
    expect(sent.every((call) => call.target === "remote")).toBe(true);
    expect(sent.some((call) => call.path.startsWith("/v1/vault/scopes"))).toBe(true);
    expect(sent.some((call) => call.path.startsWith("/v1/harness/allowlist"))).toBe(true);
    expect(commands()).not.toContain("agent_avatar");
    expect(host.textContent).toContain("Sunucudaki avatar burada gösterilmez");
    // The library of this computer is not written from a server's bot.
    expect(host.textContent).not.toContain("Listeden sil");
  });

  it("saves the bot and uploads its new avatar to the server, without touching this computer's avatar files", async () => {
    const onNavigateToList = await mountEditor();
    await click(tab("Avatar"));
    await click(button("Yeni karakter"));
    expect(button("Kitaplığa kaydet")).toBeUndefined();
    await click(button("Bitti"));
    sent.length = 0;
    await click(host.querySelector('button[type="submit"]'));
    expect(to("/agents/remote-bot", "PUT")[0]?.target).toBe("remote");
    expect(to("/agents/remote-bot/avatar", "PUT")[0]?.target).toBe("remote");
    expect(sent.every((call) => call.target === "remote")).toBe(true);
    expect(commands().filter((command) => command.startsWith("agent_avatar"))).toEqual([]);
    expect(onNavigateToList).toHaveBeenCalledWith({ saved: true, id: "remote-bot" });
  });

  it("sends nothing and keeps the edits when the server is gone", async () => {
    await act(async () => root.render(<BotEnvironment.Provider value={{ env: "remote", available: false }}><AgentEditorPage editor={{ mode: "edit", id: "remote-bot", env: "remote" }} onDirtyChange={vi.fn()} onNavigateToList={vi.fn()} /></BotEnvironment.Provider>));
    await settle();
    sent.length = 0;
    await click(host.querySelector('button[type="submit"]'));
    expect(sent.filter((call) => call.method !== "GET")).toEqual([]);
    expect(host.textContent).toContain("Bu sunucu kayıtlı değil ya da girişi kapalı");
  });
});

describe("avatar routing", () => {
  it("uploads and removes an avatar on the bot's server, and on this computer without a target", async () => {
    const upload = { image: { mime: "image/png" as const, base64: "AA" }, source: null };
    await putAgentAvatar("coder", upload, "remote");
    await deleteAgentAvatar("coder", "remote");
    expect(to("/agents/coder/avatar", "PUT")[0].target).toBe("remote");
    expect(to("/agents/coder/avatar", "DELETE")[0].target).toBe("remote");
    sent.length = 0;
    await putAgentAvatar("coder", upload);
    await deleteAgentAvatar("coder");
    expect(to("/agents/coder/avatar", "PUT")[0].target).toBeUndefined();
    expect(to("/agents/coder/avatar", "DELETE")[0].target).toBeUndefined();
  });

  it("reads this computer's avatar file only for bots of this computer", async () => {
    const agent = { id: "coder-1", name: "Coder", brand: "" } as never;
    await act(async () => root.render(<BotEnvironment.Provider value={{ env: "remote", available: true }}><AgentAvatar agent={agent} /></BotEnvironment.Provider>));
    await settle();
    expect(commands()).not.toContain("agent_avatar");
    await act(async () => root.render(<AgentAvatar agent={{ id: "coder-2", name: "Coder", brand: "" } as never} />));
    await settle();
    expect(mocks.invoke.mock.calls.filter((call) => call[0] === "agent_avatar").map((call) => call[1])).toEqual([{ agentId: "coder-2" }]);
  });
});

describe("talk to a server's bot", () => {
  it("starts the new chat on that server", () => {
    seedBotChatDraft(7, "remote-bot", "", "remote");
    expect(readWorkspaceDraft("draft:7")?.env).toBe("remote");
    seedBotChatDraft(8, "local-bot");
    expect(readWorkspaceDraft("draft:8")?.env).toBeUndefined();
  });
});
