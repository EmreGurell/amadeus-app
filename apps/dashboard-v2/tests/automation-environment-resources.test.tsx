import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AutomationEnvironment } from "@/components/app/automations/automation-environment";
import { AutomationRuns } from "@/components/app/automations/automation-runs";
import { useConnectors } from "@/hooks/use-connectors";

const mocks = vi.hoisted(() => ({ json: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json }));
vi.mock("@/hooks/use-customize-refresh", () => ({ useCustomizeRefresh: (load: () => Promise<unknown>) => { useEffect(() => { void load(); }, [load]); } }));

let root: Root;
let element: HTMLDivElement;
let oldOutput: (value: unknown) => void;
const run = { id: 4, rule_id: 1, task_id: 1, task_status: "done", task_updated_at: "now", task_error: null, detail: null, fired_at: "2026-10-01T09:00:00Z", outcome: "created", origin: "manual" } as any;
const output = (text: string) => ({ output_preview: text, output_truncated: false, error_preview: "", error_truncated: false });

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.json.mockReset().mockImplementation((_service, _method, path, _body, _timeout, _key, target) => {
    if (path.endsWith("/output") && !target) return new Promise((resolve) => { oldOutput = resolve; });
    if (path.endsWith("/output")) return Promise.resolve(output("Uzak çıktı"));
    if (path === "/skills") return Promise.resolve([{ id: "connector", type: "mcp", connection: {} }]);
    if (path === "/gmail/status" || path === "/discord/status") return Promise.resolve({ connected: true });
    if (path === "/v1/skills/test-connection") return Promise.resolve({ connected: true });
    throw new Error(`unexpected ${path}`);
  });
  element = document.createElement("div"); document.body.append(element); root = createRoot(element);
});
afterEach(async () => { await act(async () => root.unmount()); element.remove(); });

function Output({ env }: { env: string }) {
  return <AutomationEnvironment.Provider value={env}><AutomationRuns key={env} items={[run]} loading={false} hasMore={false} error={null} onLoadMore={() => {}} /></AutomationEnvironment.Provider>;
}
async function expand() { await act(async () => { element.querySelector("[data-task-row] button")!.dispatchEvent(new MouseEvent("click", { bubbles: true })); }); }

it("does not reuse or apply a delayed output for the same rule and run on another environment", async () => {
  await act(async () => { root.render(<Output env="local" />); });
  await expand();
  await act(async () => { root.render(<Output env="remote" />); });
  await expand();
  expect(element.textContent).toContain("Uzak çıktı");
  await act(async () => { oldOutput(output("Eski çıktı")); });
  expect(element.textContent).not.toContain("Eski çıktı");
  expect(mocks.json.mock.calls.filter((call) => call[2].endsWith("/output")).map((call) => call[6])).toEqual([undefined, "remote"]);
});

let connectors: ReturnType<typeof useConnectors>;
function Connectors({ env }: { env: string }) { connectors = useConnectors(env); return <span>{connectors.gmailStatus}</span>; }
it("reads connector status and tests each dependency on the selected gateway", async () => {
  await act(async () => { root.render(<Connectors key="remote" env="remote" />); });
  expect(element.textContent).toBe("connected");
  for (const path of ["/skills", "/gmail/status", "/discord/status", "/v1/skills/test-connection"]) {
    expect(mocks.json.mock.calls.some((call) => call[2] === path && call[6] === "remote")).toBe(true);
  }
});

it("keeps connector mutations on the same server", async () => {
  mocks.json.mockImplementation((_service, method, path, _body, _timeout, _key, target) => {
    if (path === "/skills") return Promise.resolve([]);
    if (path === "/gmail/status" || path === "/discord/status") return Promise.resolve({ connected: true });
    if (method === "PUT" || method === "DELETE" || path === "/gmail/disconnect") return Promise.resolve({});
    throw new Error(`unexpected ${path} ${target}`);
  });
  await act(async () => { root.render(<Connectors key="remote" env="remote" />); });
  await act(async () => { await connectors.toggleActive({ id: "connector", active: true } as any, false); await connectors.remove({ id: "connector" } as any); await connectors.disconnectGmail(); });
  for (const [method, path] of [["PUT", "/skills/connector"], ["DELETE", "/skills/connector"], ["POST", "/gmail/disconnect"]]) {
    expect(mocks.json.mock.calls.some((call) => call[1] === method && call[2] === path && call[6] === "remote")).toBe(true);
  }
});
