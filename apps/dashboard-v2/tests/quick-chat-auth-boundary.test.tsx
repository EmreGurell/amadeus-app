import { act, useEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QuickChatAuthBoundary } from "@/components/app/quick-chat-auth-boundary";
const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), listen: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/event", () => ({ listen: mocks.listen }));
let root: Root, container: HTMLDivElement;
let handlers: Map<string, (event: { payload: unknown }) => void>;
const mounted = vi.fn();
function Composer() {
  const [text, setText] = useState(""); useEffect(() => { mounted(); }, []);
  return <div data-composer><input value={text} onChange={(event) => setText(event.target.value)} /></div>;
}
async function render() { await act(async () => { root.render(<QuickChatAuthBoundary><Composer /></QuickChatAuthBoundary>); }); }
async function event(name: string, payload: unknown = null) { await act(async () => { handlers.get(name)?.({ payload }); }); }
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true; handlers = new Map(); mounted.mockClear();
  mocks.apiJson.mockReset().mockResolvedValue({ setup_required: false, id: "test-user" });
  mocks.listen.mockReset().mockImplementation(async (name: string, handler: (event: { payload: unknown }) => void) => {
    handlers.set(name, handler); return () => handlers.delete(name);
  });
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });
it("keeps Quick Chat locked without a valid backend session and rechecks when shown", async () => {
  mocks.apiJson.mockImplementation(async (_service, _method, path) => {
    if (path === "/auth/me") throw new Error("private diagnostic"); return { setup_required: false };
  });
  await render(); expect(mounted).not.toHaveBeenCalled(); expect(container.textContent).toContain("ana pencerede");
  expect(container.textContent).not.toContain("private diagnostic");
  mocks.apiJson.mockResolvedValue({ setup_required: false, id: "test-user" }); await event("quick-chat-shown");
  expect(mounted).toHaveBeenCalledOnce();
  expect(mocks.apiJson).toHaveBeenLastCalledWith("backend", "GET", "/auth/me");
});
it("does not emit an unauthorized request during first-run setup", async () => {
  mocks.apiJson.mockResolvedValue({ setup_required: true }); await render();
  expect(mocks.apiJson).toHaveBeenCalledExactlyOnceWith("backend", "GET", "/auth/status");
  expect(mounted).not.toHaveBeenCalled();
});
it("places checking and locked content at the bottom of the full-height webview", async () => {
  let resolve!: (value: { setup_required: boolean }) => void;
  mocks.apiJson.mockReturnValue(new Promise((yes) => { resolve = yes; }));
  await render();
  const status = container.querySelector('[role="status"]')!;
  const frame = status.parentElement!.parentElement!;
  expect(frame.classList.contains("h-dvh")).toBe(true);
  expect(frame.classList.contains("items-end")).toBe(true);
  expect(frame.classList.contains("items-center")).toBe(false);
  expect(status.parentElement!.classList.contains("rounded-xl")).toBe(true);
  await act(async () => resolve({ setup_required: true }));
  expect(frame.contains(container.querySelector("button"))).toBe(true);
  expect(frame.textContent).toContain("ana pencerede");
});
it("locks on expiry and preserves composer text across validated main-window login", async () => {
  await render(); const input = container.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Taslak");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await event("backend-session-expired"); expect(container.querySelector<HTMLElement>("[data-composer]")!.style.display).toBe("none");
  await event("desktop-auth-changed", { authenticated: true, reset: false }); expect(container.querySelector("input")?.value).toBe("Taslak");
  expect(container.querySelector<HTMLElement>("[data-composer]")!.style.display).toBe("");
  await event("desktop-auth-changed", { authenticated: false, reset: false }); expect(container.querySelector<HTMLElement>("[data-composer]")!.style.display).toBe("none");
});
it("does not trust a cross-window authenticated notification without validation", async () => {
  mocks.apiJson.mockRejectedValue("unavailable"); await render(); await event("desktop-auth-changed", { authenticated: true, reset: false });
  expect(mounted).not.toHaveBeenCalled(); expect(container.textContent).toContain("ana pencerede");
  await act(async () => root.render(<div />)); expect(handlers.size).toBe(0);
});

it("discards Quick Chat drafts on explicit logout and on account change", async () => {
  await render(); const input = container.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Önceki taslak");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await event("desktop-auth-changed", { authenticated: false, reset: true });
  expect(container.querySelector("[data-composer]")).toBeNull();
  await event("desktop-auth-changed", { authenticated: true, reset: false });
  expect(container.querySelector("input")?.value).toBe("");
  await act(async () => {
    const field = container.querySelector("input")!;
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "Başka taslak");
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await event("backend-session-expired");
  mocks.apiJson.mockResolvedValue({ setup_required: false, id: "other-user" });
  await event("desktop-auth-changed", { authenticated: true, reset: false });
  expect(container.querySelector("input")?.value).toBe("");
});

it("reinstalls failed subscriptions before retrying Quick Chat authentication", async () => {
  mocks.listen.mockRejectedValueOnce("unavailable"); await render();
  expect(mocks.apiJson).not.toHaveBeenCalled();
  await act(async () => container.querySelector("button")!.click());
  expect(handlers.size).toBe(3); expect(mounted).toHaveBeenCalledOnce();
});

it("never remounts a standalone chat seed under a different account", async () => {
  await act(async () => root.render(<QuickChatAuthBoundary lockAccount><Composer /></QuickChatAuthBoundary>));
  expect(mounted).toHaveBeenCalledOnce();
  await event("desktop-auth-changed", { authenticated: false, reset: true });
  mocks.apiJson.mockResolvedValue({ setup_required: false, id: "other-user" });
  await event("desktop-auth-changed", { authenticated: true, reset: false });
  expect(container.querySelector("[data-composer]")).toBeNull();
  expect(mounted).toHaveBeenCalledOnce();
});
