import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AutomationsPage } from "@/components/app/automations/automations-page";

const mocks = vi.hoisted(() => ({ json: vi.fn(), cancel: vi.fn() }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json, apiStream: () => ({ done: new Promise(() => {}), cancel: mocks.cancel }) }));
vi.mock("@/lib/connection-client", async () => ({ ...await vi.importActual<typeof import("@/lib/connection-client")>("@/lib/connection-client"), useServers: () => ({ list: { servers: [{ id: "remote", name: "Test sunucu", signed_in: true }] } }) }));
vi.mock("@/components/app/model-picker", () => ({ useModelPickerCatalog: () => ({ accounts: [], providers: [], loaded: true, accountsLoaded: true }), ModelPicker: () => <span /> }));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => async () => true }));
vi.mock("@/hooks/use-connectors", () => ({ useConnectors: () => ({ gmailStatus: "disconnected", discordStatus: "disconnected" }) }));
vi.mock("@/components/app/automations/automation-list", () => ({ AutomationList: ({ onOpenNew }: any) => <button onClick={() => onOpenNew(null)}>Yeni</button> }));

let root: Root;
let element: HTMLDivElement;
function Harness() {
  const [route, setRoute] = useState<any>({ page: "automations", automationId: "new" });
  return <AutomationsPage route={route} projects={[]} onNavigate={(next) => { setRoute(next); return true; }} onCreated={() => {}} onDirtyChange={() => {}} openAccountSettings={() => {}} />;
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  globalThis.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  mocks.cancel.mockReset().mockResolvedValue(undefined);
  mocks.json.mockReset().mockImplementation((_service, _method, path) => Promise.resolve(path.startsWith("/rules/runs/summary") ? { days: [], rules: {} } : []));
  element = document.createElement("div"); document.body.append(element); root = createRoot(element);
});
afterEach(async () => { await act(async () => root.unmount()); element.remove(); });

it("discards the mounted editor form on an approved environment switch and closes its stream", async () => {
  await act(async () => { root.render(<Harness />); });
  const input = element.querySelector('input[placeholder="Otomasyon adı"]') as HTMLInputElement;
  expect(input).not.toBeNull();
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Yerel taslak"); input.dispatchEvent(new Event("input", { bubbles: true })); });
  expect(input.value).toBe("Yerel taslak");
  const select = element.querySelector("select") as HTMLSelectElement;
  await act(async () => { select.value = "remote"; select.dispatchEvent(new Event("change", { bubbles: true })); });
  expect(mocks.cancel).toHaveBeenCalled();
  expect(element.querySelector('input[placeholder="Otomasyon adı"]')).toBeNull();
  await act(async () => { [...element.querySelectorAll("button")].find((button) => button.textContent === "Yeni")!.click(); });
  expect((element.querySelector('input[placeholder="Otomasyon adı"]') as HTMLInputElement).value).toBe("");
});
