import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { agentTarget, fetchModelCatalog, forgetModelCatalog, type ChatTarget, type ModelPickerCatalog } from "@/components/app/model-picker";
import { useChatSlashMenu } from "@/hooks/use-chat-slash-menu";
import { parseComposerTransferSeed } from "@/lib/composer-transfer";
import type { AccountStatus, Agent, Provider } from "@/lib/api";

// H3.6d: the slash menu's reasoning levels for a native agent, and its effort across a composer transfer.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.apiJson, onBackendReady: vi.fn(async () => () => undefined),
}));

const providers = [{ id: "deepseek", label: "DeepSeek", unit: "", kind: "api", logo_id: "deepseek" },
  { id: "lmstudio", label: "LM Studio", unit: "", kind: "api", logo_id: "lmstudio" }] as Provider[];
const accounts = [
  { id: "ds-1", brand: "deepseek", model: "ds-flash", active: true, in_cooldown: false, cooldown_until: null },
  { id: "lm-1", brand: "lmstudio", model: "qwen", active: true, in_cooldown: false, cooldown_until: null },
] as AccountStatus[];
const catalog: ModelPickerCatalog = { providers, accounts, loaded: true, accountsLoaded: true, refresh: vi.fn(async () => undefined) };
const ds = { id: "ds", name: "DS", brand: "deepseek", engine: "native", disabled: false } as Agent;
const lm = { id: "lm", name: "LM", brand: "lmstudio", engine: "native", disabled: false } as Agent;

let root: Root | undefined;
let menu: ReturnType<typeof useChatSlashMenu> | undefined;
const onTarget = vi.fn();
function Harness({ target, text }: { target: ChatTarget; text: string }) {
  menu = useChatSlashMenu({ text, enabled: true, readOnly: false, locked: false, target, catalog, skills: [], selectedSkillIds: [],
    chatProjects: [], onTextChange: vi.fn(), onTarget, onSkillSelect: vi.fn(), onOpenModelPicker: vi.fn() });
  return null;
}
const render = (target: ChatTarget, text = "/") => act(() => root!.render(<Harness target={target} text={text} />));
const ids = () => menu?.groups.flatMap((group) => group.items.map((item) => item.id)) ?? [];

beforeEach(async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  onTarget.mockReset();
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, _m: string, path: string) => path.includes("ds-1")
    ? { account_id: "ds-1", models: [{ id: "ds-flash", label: "Flash", reasoning_efforts: ["low", "high"], fast_supported: false }] }
    : { account_id: "lm-1", models: [{ id: "qwen", label: "qwen", fast_supported: false }] });
  await fetchModelCatalog("deepseek", "ds-1");
  await fetchModelCatalog("lmstudio", "lm-1");
  const host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = "";
  forgetModelCatalog("deepseek", "ds-1"); forgetModelCatalog("lmstudio", "lm-1");
});

it("lists a native agent's levels and chooses one, without Fast", () => {
  render(agentTarget(ds, "high"));
  expect(ids()).toContain("reasoning");
  expect(ids()).not.toContain("fast");
  expect(menu!.groups[0].items.find((item) => item.id === "reasoning")?.description).toBe("High");
  act(() => menu!.onChoose(menu!.groups[0].items.find((item) => item.id === "reasoning")!));
  expect(ids()).toEqual(["effort:default", "effort:low", "effort:high"]);
  act(() => menu!.onChoose(menu!.groups[0].items.find((item) => item.id === "effort:low")!));
  expect(onTarget).toHaveBeenLastCalledWith(agentTarget(ds, "low"));
});

it("has no reasoning command for an agent whose model lists none", () => {
  render(agentTarget(lm));
  expect(ids()).not.toContain("reasoning");
});

it("carries a native agent's effort across a composer transfer, and nothing else new", () => {
  const seed = (target: unknown) => ({
    version: 1, scopeKey: "draft:3", scopeRevision: 0, route: { page: "chat", sessionId: null, draftId: 3 },
    composer: { text: "", skillIds: [], projectId: null, chatProjectId: null, target, env: "local", approvalMode: "ask", planMode: false },
    attachments: [], scrollTop: 0,
  });
  expect(parseComposerTransferSeed(seed({ kind: "agent", agentId: "ds", effort: "high" })).composer.target)
    .toEqual({ kind: "agent", agentId: "ds", effort: "high" });
  expect(parseComposerTransferSeed(seed({ kind: "agent", agentId: "ds" })).composer.target).toEqual({ kind: "agent", agentId: "ds" });
  expect(() => parseComposerTransferSeed(seed({ kind: "agent", agentId: "ds", effort: 7 }))).toThrow();
  expect(() => parseComposerTransferSeed(seed({ kind: "agent", agentId: "ds", model: "x" }))).toThrow();
});
