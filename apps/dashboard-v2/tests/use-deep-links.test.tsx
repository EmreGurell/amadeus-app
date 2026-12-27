import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { useDeepLinks } from "@/hooks/use-deep-links";
import { dispatchDeepLink, serverKey } from "@/lib/deep-link";
import { resetServersForTests, connectionClient, type ServerList } from "@/lib/connection-client";
import { encodeSessionId, resetSessionSlotsForTests } from "@/lib/session-ref";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));

let root: Root | null = null;
let container: HTMLElement | null = null;
const navigate = vi.fn();
const notify = vi.fn();

function Harness() { useDeepLinks(navigate, notify); return null; }
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

beforeEach(() => {
  localStorage.clear(); resetSessionSlotsForTests(); resetServersForTests(); navigate.mockReset(); notify.mockReset();
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
  act(() => root?.render(<Harness />));
});
afterEach(() => { act(() => root?.unmount()); container?.remove(); vi.restoreAllMocks(); });

const list: ServerList = { default_env: "local", servers: [{ id: "mine", name: "n", url: "https://agents.example.test/", signed_in: true }] };

it("opens a local chat link", async () => {
  dispatchDeepLink("amadeus://chat/9"); await settle();
  expect(navigate).toHaveBeenCalledWith({ page: "chat", sessionId: 9 });
});

it("maps a server link to the server this install saved, loading the list when needed", async () => {
  vi.spyOn(connectionClient, "list").mockResolvedValue(list);
  dispatchDeepLink("amadeus://chat/4?server=" + serverKey("https://agents.example.test")); await settle();
  expect(navigate).toHaveBeenCalledWith({ page: "chat", sessionId: encodeSessionId("mine", 4) });
  expect(notify).not.toHaveBeenCalled();
});

it("tells the reader when the server is not saved, and does not navigate", async () => {
  vi.spyOn(connectionClient, "list").mockResolvedValue(list);
  dispatchDeepLink("amadeus://chat/4?server=" + serverKey("https://other.example.test")); await settle();
  expect(navigate).not.toHaveBeenCalled();
  expect(notify).toHaveBeenCalledWith(expect.objectContaining({ title: "Sunucu kayıtlı değil" }));
});

it("ignores a malformed link silently", async () => {
  dispatchDeepLink("amadeus://chat/abc"); await settle();
  expect(navigate).not.toHaveBeenCalled(); expect(notify).not.toHaveBeenCalled();
});
