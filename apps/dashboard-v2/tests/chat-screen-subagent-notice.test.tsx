// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { ChatSession } from "@/lib/api";
import { resetSessionSlotsForTests } from "@/lib/session-ref";

// H7.3e-1b in the mounted ChatScreen: a sub-agent's notice is a mark above the composer and one system notification,
// never a row of the chat's own stream.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), list: vi.fn(), events: vi.fn(), notify: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.apiJson, apiStream: vi.fn(),
  apiJsonWithTimeout: async (_service: string, _method: string, path: string) =>
    path.startsWith("/v1/chat/subagents?") ? mocks.list(path) : path.startsWith("/v1/harness/events") ? mocks.events(path) : [] }));
vi.mock("@/lib/desktop-bridge", async (original) => ({ ...await original<object>(), notifyAgentNotice: mocks.notify }));
import { ChatScreen } from "@/components/app/chat-screen";

const AT = "2026-12-10T10:05:00Z";
const row: ChatSession = { id: 900, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
  project_id: null, adhoc_workdir: null, cli_session_id: "cli-1", title: "Rapor işi", created_at: AT, parent_session_id: null };
const answer = (id: string, kind: string) => ({ room: { id: "r1", status: "open", created_at: AT }, root_agent_id: "root", delivered_seq: 0,
  pending: [], subagents: [{ agent_id: "coder", session_id: "room.coder", task: "Raporla", state: "done", awaiting_approval: false,
    joined_at: AT, last_message: "", queued: [], last_notice: { id, at: AT, kind } }] });

let root: Root;
let container: HTMLDivElement;
const settle = (ms = 20) => act(async () => { await new Promise((resolve) => setTimeout(resolve, ms)); });
const strip = () => container.querySelector('[aria-label="Yardımcı bot haberleri"]');

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  localStorage.clear();
  resetSessionSlotsForTests();
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  vi.spyOn(document, "hasFocus").mockReturnValue(false);
  mocks.notify.mockReset().mockResolvedValue(true);
  mocks.events.mockReset().mockResolvedValue({ events: [] });
  mocks.list.mockReset().mockResolvedValue(answer("old", "notice"));
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, _method: string, path: string) =>
    path.endsWith("/messages/snapshot") ? { items: [], count: 0, last_id: null } : []);
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("marks a sub-agent's delivery above the composer, announces only the new one and opens the sub-agents", async () => {
  const noop = vi.fn();
  await act(async () => root.render(<ChatScreen sessionId={row.id} draftId={1} sessions={[row]} projects={[]}
    onSessionCreated={noop} onTranscriptAttachmentIdsChanged={noop} onSessionsChanged={noop} onForkEdit={noop}
    onForkBranch={noop} onForkAutoSendStarted={() => false} openSettings={noop} rightPanelOpen={false}
    onOpenRightPanel={noop} onOpenCustomize={noop} />));
  await vi.waitFor(() => expect(strip()?.textContent).toContain("haber verdi"));
  expect(mocks.notify).not.toHaveBeenCalled();

  mocks.list.mockResolvedValue(answer("new", "file"));
  await act(async () => { window.dispatchEvent(new Event("focus")); });
  await vi.waitFor(() => expect(strip()?.textContent).toContain("dosya gönderdi"));
  await settle();
  expect(mocks.notify).toHaveBeenCalledTimes(1);
  expect(mocks.notify.mock.calls[0].slice(0, 2)).toEqual(["new", "Rapor işi"]);
  expect(mocks.notify.mock.calls[0][2]).toMatch(/dosya gönderdi$/);
  // The mark only: no row in the stream.
  expect(container.querySelectorAll("[data-user-notice], [data-user-file], [data-user-artifact]")).toHaveLength(0);

  await act(async () => { [...strip()!.querySelectorAll("button")].find((b) => b.textContent === "Görüntüle")!.click(); });
  // The sub-agent's own view is open (an overlay at this width), so the mark is gone.
  await vi.waitFor(() => expect(strip()).toBeNull());
  expect(mocks.events).toHaveBeenCalledWith(expect.stringContaining("room.coder"));
});
