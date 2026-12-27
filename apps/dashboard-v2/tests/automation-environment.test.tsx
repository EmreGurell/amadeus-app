import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AutomationsPage } from "@/components/app/automations/automations-page";

const mocks = vi.hoisted(() => ({ json: vi.fn(), stream: vi.fn(), listProps: null as any, editorProps: null as any }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json, apiStream: mocks.stream,
}));
vi.mock("@/lib/connection-client", async () => ({
  ...await vi.importActual<typeof import("@/lib/connection-client")>("@/lib/connection-client"),
  useServers: () => ({ list: { default_env: "local", servers: [{ id: "remote", name: "Test sunucu", signed_in: true }] }, error: false }),
}));
vi.mock("@/components/app/model-picker", () => ({ useModelPickerCatalog: (env: string) => ({ env, accounts: [], providers: [] }) }));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => async () => true }));
vi.mock("@/components/app/automations/automation-list", () => ({ AutomationList: (props: any) => { mocks.listProps = props; return <div data-testid="list">{props.rules?.map((rule: any) => rule.name).join(",")}</div>; } }));
vi.mock("@/components/app/automations/automation-editor", () => ({ AutomationEditor: (props: any) => { mocks.editorProps = props; return <div data-testid="editor" />; } }));

let element: HTMLDivElement;
let root: Root;
let navigate: ReturnType<typeof vi.fn>;
let localRuleResolve: ((value: unknown) => void) | undefined;
const summary = { days: [], rules: {} };

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.listProps = null; mocks.editorProps = null; localRuleResolve = undefined;
  mocks.json.mockReset().mockImplementation((_service: string, method: string, path: string, _body: unknown, _timeout: unknown, _key: unknown, target: string | undefined) => {
    if (path === "/rules" && method === "GET" && !target) return new Promise((resolve) => { localRuleResolve = resolve; });
    if (path === "/rules" && method === "GET") return Promise.resolve([{ id: 1, name: "Uzak" }]);
    if (path.startsWith("/rules/runs/summary")) return Promise.resolve(summary);
    if (path === "/agents") return Promise.resolve([{ id: target ? "remote-agent" : "local-agent", disabled: false }]);
    if (path === "/skills" || path === "/projects") return Promise.resolve([]);
    if (path.endsWith("/run")) return Promise.resolve({ run: { outcome: "created", detail: null }, task: null });
    return Promise.resolve({});
  });
  mocks.stream.mockReset().mockImplementation(() => ({ done: new Promise(() => {}), cancel: async () => {} }));
  navigate = vi.fn(() => true);
  element = document.createElement("div"); document.body.append(element); root = createRoot(element);
});
afterEach(async () => { await act(async () => root.unmount()); element.remove(); });

async function render(route: any = { page: "automations" }) {
  await act(async () => { root.render(<AutomationsPage route={route} projects={[]} onNavigate={navigate} onCreated={() => {}} onDirtyChange={() => {}} openAccountSettings={() => {}} />); });
}
async function selectRemote() {
  const select = element.querySelector('select[aria-label="Otomasyon ortamı"]') as HTMLSelectElement;
  await act(async () => { select.value = "remote"; select.dispatchEvent(new Event("change", { bubbles: true })); });
}

it("isolates delayed local rules and routes data, stream and manual run to the chosen server", async () => {
  await render();
  await selectRemote();
  expect(element.textContent).toContain("Uzak");
  await act(async () => { localRuleResolve?.([{ id: 1, name: "Eski yerel" }]); });
  expect(element.textContent).not.toContain("Eski yerel");
  expect(mocks.listProps.agents[0].id).toBe("remote-agent");
  expect(mocks.listProps.catalog.env).toBe("remote");
  expect(mocks.json.mock.calls.some((call) => call[2] === "/projects" && call[6] === "remote")).toBe(true);
  expect(mocks.stream.mock.calls.some((call) => call[2].startsWith("/events/stream") && call[6] === "remote")).toBe(true);
  await act(async () => { mocks.listProps.onRun({ id: 1 }); await Promise.resolve(); });
  expect(mocks.json.mock.calls.some((call) => call[2] === "/rules/1/run" && call[6] === "remote")).toBe(true);
});

it("keeps the editor and current environment when leaving is rejected", async () => {
  navigate.mockReturnValue(false);
  await render({ page: "automations", automationId: "new" });
  await selectRemote();
  expect((element.querySelector("select") as HTMLSelectElement).value).toBe("local");
  expect(element.querySelector('[data-testid="editor"]')).not.toBeNull();
  expect(mocks.json.mock.calls.some((call) => call[6] === "remote")).toBe(false);
});

it("does not navigate to a draft returned after an environment switch", async () => {
  let resolveDraft!: (value: unknown) => void;
  mocks.json.mockImplementation((...args: unknown[]) => {
    const [service, method, path, , , , target] = args;
    if (path === "/rules/draft-from-text") return new Promise((resolve) => { resolveDraft = resolve; });
    if (path === "/agents") return Promise.resolve([{ id: target ? "remote-agent" : "local-agent", disabled: false }]);
    if (path === "/rules") return Promise.resolve([]);
    if (typeof path === "string" && path.startsWith("/rules/runs/summary")) return Promise.resolve(summary);
    if (path === "/skills" || path === "/projects") return Promise.resolve([]);
    throw new Error(`unexpected ${service} ${method} ${path}`);
  });
  await render();
  let draft!: Promise<void>;
  await act(async () => { draft = mocks.listProps.onDraft("test", { kind: "agent", agentId: "local-agent" }); });
  await selectRemote();
  await act(async () => { resolveDraft({ sources: [], delivery_targets: [] }); await draft; });
  expect(navigate).not.toHaveBeenCalled();
});
