import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { useModelPickerCatalog, type ModelPickerCatalog } from "@/components/app/model-picker";

const mocks = vi.hoisted(() => ({ json: vi.fn() }));
vi.mock("@/lib/api", async () => ({
  ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"),
  apiJson: mocks.json, onBackendReady: vi.fn(async () => () => undefined),
}));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));

const account = (id: string) => ({ id, brand: "claude", active: true, in_cooldown: false, cooldown_until: null, model: null });
let root: Root, container: HTMLDivElement;
let seen: { env: string; accounts: string[]; loaded: boolean }[];
function Probe({ env }: { env: string }) {
  const catalog: ModelPickerCatalog = useModelPickerCatalog(env);
  seen.push({ env, accounts: catalog.accounts.map((item) => item.id), loaded: catalog.loaded });
  return null;
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  seen = [];
  mocks.json.mockReset().mockImplementation(async (_service: string, _method: string, path: string, ...rest: unknown[]) => {
    const server = rest[3] === "srv1";
    if (path === "/accounts/providers") return { providers: [{ id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" }] };
    if (path === "/accounts") return [account(server ? "claude-srv" : "claude-mac")];
    throw new Error(`Unexpected ${path}`);
  });
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; });

it("reads each environment's own accounts and never hands out another's, not even for one render", async () => {
  await act(async () => { root.render(<Probe env="local" />); });
  expect(seen.at(-1)).toEqual({ env: "local", accounts: ["claude-mac"], loaded: true });
  expect(mocks.json).toHaveBeenCalledWith("backend", "GET", "/accounts");
  seen = [];
  await act(async () => { root.render(<Probe env="srv1" />); });
  // The first render for the new environment already shows nothing of this Mac's.
  expect(seen[0]).toEqual({ env: "srv1", accounts: [], loaded: false });
  expect(seen.every((entry) => !entry.accounts.includes("claude-mac"))).toBe(true);
  expect(seen.at(-1)).toEqual({ env: "srv1", accounts: ["claude-srv"], loaded: true });
  expect(mocks.json).toHaveBeenCalledWith("backend", "GET", "/accounts", undefined, undefined, undefined, "srv1");
  seen = [];
  await act(async () => { root.render(<Probe env="local" />); });
  expect(seen[0].accounts).toEqual([]);
  expect(seen.at(-1)?.accounts).toEqual(["claude-mac"]);
});
