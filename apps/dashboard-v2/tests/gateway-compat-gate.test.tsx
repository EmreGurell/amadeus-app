import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { GatewayCompatGate } from "@/components/app/gateway-compat-gate";
import { checkGatewayCompat, useGatewayMeta } from "@/lib/gateway-compat";
import { ApiError } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...(await original<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(), emit: vi.fn() }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
beforeEach(() => { mocks.apiJson.mockReset(); host = document.createElement("div"); document.body.append(host); root = createRoot(host); });
afterEach(() => { act(() => root.unmount()); host.remove(); });
const meta = (over = {}) => ({ api_version: 1, min_client_api: 1, capabilities: ["chat.stream", "attachments", "vault.search", "rooms", "skills", "harness"], gateway_version: "abc", ...over });
async function mount() {
  await act(async () => { root.render(<GatewayCompatGate><p data-app>uygulama</p></GatewayCompatGate>); });
}

test("compatible gateway renders the app without notices", async () => {
  mocks.apiJson.mockResolvedValue(meta());
  await mount();
  expect(host.querySelector("[data-app]")).not.toBeNull();
  expect(host.querySelector("[role=alert],[role=status]")).toBeNull();
});

test("client too old blocks the app and retry re-checks", async () => {
  mocks.apiJson.mockResolvedValue(meta({ min_client_api: 99 }));
  await mount();
  expect(host.querySelector("[data-app]")).toBeNull();
  expect(host.textContent).toContain("uyumsuz");
  mocks.apiJson.mockResolvedValue(meta());
  await act(async () => { host.querySelector("button")!.click(); });
  expect(host.querySelector("[data-app]")).not.toBeNull();
});

test("missing required capability blocks, missing optional only warns", async () => {
  mocks.apiJson.mockResolvedValue(meta({ capabilities: ["attachments"] }));
  await mount();
  expect(host.querySelector("[data-app]")).toBeNull();
  mocks.apiJson.mockResolvedValue(meta({ capabilities: ["chat.stream"] }));
  await act(async () => { host.querySelector("button")!.click(); });
  expect(host.querySelector("[data-app]")).not.toBeNull();
  expect(host.querySelector("[role=status]")?.textContent).toContain("isteğe bağlı");
});

test("old gateway without /v1/meta (404) warns but does not block; unreachable stays silent", async () => {
  mocks.apiJson.mockRejectedValue(new ApiError(404, "not found"));
  await mount();
  expect(host.querySelector("[data-app]")).not.toBeNull();
  expect(host.querySelector("[role=status]")?.textContent).toContain("doğrulanamadı");
  expect(await (async () => { mocks.apiJson.mockRejectedValue(new ApiError(0, "x")); return checkGatewayCompat(); })()).toEqual({ status: "unreachable" });
});

// Cold start: the app starts the gateway only after the backend is up, so the first question comes too early.
test("asks again until the gateway answers, then its capabilities reach the app and it stops asking", async () => {
  vi.useFakeTimers();
  try {
    const Capabilities = () => <p data-caps>{useGatewayMeta()?.capabilities.join(",") ?? "yok"}</p>;
    mocks.apiJson.mockRejectedValue(new ApiError(0, "x"));
    await act(async () => { root.render(<GatewayCompatGate><Capabilities /></GatewayCompatGate>); });
    expect(host.querySelector("[data-caps]")?.textContent).toBe("yok");
    await act(async () => { await vi.advanceTimersByTimeAsync(3_000); });
    expect(mocks.apiJson.mock.calls.length).toBe(3);
    mocks.apiJson.mockResolvedValue(meta({ capabilities: ["chat.stream", "attachments", "vault.search", "rooms", "skills", "harness", "chat.claude_import"] }));
    await act(async () => { await vi.advanceTimersByTimeAsync(4_000); });
    expect(host.querySelector("[data-caps]")?.textContent).toContain("chat.claude_import");
    const asked = mocks.apiJson.mock.calls.length;
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(mocks.apiJson.mock.calls.length).toBe(asked);
  } finally { vi.useRealTimers(); }
});
