// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { resetSessionSlotsForTests } from "@/lib/session-ref";
import { resetPlanModeMemory } from "@/hooks/use-chat-plan-mode";
import { clearAllWorkspaceDrafts } from "@/lib/chat-workspace";
import { seedBotChatDraft } from "@/lib/bot-chat";
import { readStoredTarget } from "@/components/app/model-picker";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiStream: vi.fn(), apiJsonCancellable: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null) }));
vi.mock("@tauri-apps/api/event", () => ({ listen: vi.fn(async () => () => {}) }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("voice-glow", () => ({ VoiceBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("border-beam", () => ({ BorderBeam: ({ children }: { children?: ReactNode }) => <>{children}</> }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: mocks.apiJson, apiStream: mocks.apiStream, apiJsonCancellable: mocks.apiJsonCancellable };
});
import { ChatScreen } from "@/components/app/chat-screen";

const providers = [{ id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" }];
const agents = [
  { id: "researcher", name: "RESEARCHER", brand: "claude", engine: null, model: null, disabled: false, skill_ids: [] },
  { id: "coder", name: "CODER", brand: "claude", engine: null, model: null, disabled: false, skill_ids: [] },
  { id: "my-bot", name: "Muhasebeci", brand: "claude", engine: null, model: null, disabled: false, skill_ids: [] },
];
const STORED_TARGET_KEY = "amadeus:chat-target";
let root: Root, host: HTMLDivElement;

async function settle() { await act(async () => { await new Promise((resolve) => setTimeout(resolve, 30)); }); }
async function mount(draftId: number) {
  const noop = vi.fn();
  await act(async () => root.render(<ChatScreen sessionId={null} draftId={draftId} sessions={[]} projects={[]}
    onSessionCreated={noop} onTranscriptAttachmentIdsChanged={noop} onSessionsChanged={noop} onForkEdit={noop}
    onForkBranch={noop} onForkAutoSendStarted={() => false} openSettings={noop} rightPanelOpen={false}
    onOpenRightPanel={noop} onOpenCustomize={noop} />));
  await settle();
}
const welcome = () => host.querySelector<HTMLElement>("[data-bot-welcome]");
const composer = () => host.querySelector<HTMLTextAreaElement>("textarea")!;
const chip = () => host.querySelector<HTMLButtonElement>('button[aria-label^="Bot veya model:"]')!;
const promptButtons = () => Array.from(welcome()?.querySelectorAll("button") ?? []);

beforeEach(() => {
  localStorage.clear();
  clearAllWorkspaceDrafts();
  resetPlanModeMemory();
  resetSessionSlotsForTests();
  vi.stubGlobal("matchMedia", (query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  Element.prototype.scrollIntoView = () => {};
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  mocks.apiStream.mockReset().mockImplementation(() => ({ done: new Promise(() => {}), cancel: vi.fn(async () => undefined) }));
  mocks.apiJsonCancellable.mockReset().mockImplementation(() => ({ promise: Promise.resolve({ brand: "claude", image: true, pdf: true, text: true }), cancel: vi.fn() }));
  mocks.apiJson.mockReset().mockImplementation(async (_service: string, _method: string, path: string) => {
    if (path === "/accounts/providers") return { providers };
    if (path === "/agents") return agents;
    if (path.endsWith("/messages/snapshot")) return { items: [], count: 0, last_id: null };
    return [];
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.unstubAllGlobals(); });

describe("seedBotChatDraft", () => {
  it("seeds only its own draft and leaves the remembered target alone", async () => {
    localStorage.setItem(STORED_TARGET_KEY, JSON.stringify({ kind: "brand", brand: "claude" }));
    const before = JSON.stringify(readStoredTarget());
    seedBotChatDraft(41, "coder", "Şunu yap");
    expect(JSON.stringify(readStoredTarget())).toBe(before);
    await mount(42);
    expect(welcome()).toBeNull();
    expect(composer().value).toBe("");
  });
});

describe("a new chat started with a bot", () => {
  it("targets that bot, prefills the composer, and sends nothing", async () => {
    seedBotChatDraft(51, "researcher", "Şu konuyu araştır.");
    await mount(51);
    expect(composer().value).toBe("Şu konuyu araştır.");
    expect(chip().getAttribute("aria-label")).toContain("RESEARCHER");
    expect(mocks.apiStream).not.toHaveBeenCalled();
    expect(mocks.apiJson.mock.calls.some((call) => call[1] === "POST" && String(call[2]).includes("/chat"))).toBe(false);
    // The target other new chats start with is untouched.
    expect(readStoredTarget()).toBeNull();
  });

  it("shows the bot's portrait, its Turkish title and its example requests instead of the generic welcome", async () => {
    seedBotChatDraft(52, "researcher");
    await mount(52);
    const box = welcome()!;
    expect(box.getAttribute("data-bot-welcome")).toBe("researcher");
    expect(box.querySelector("img")?.getAttribute("src")).toContain("/arastirmaci.webp");
    expect(box.querySelector("h2")?.textContent).toBe("Araştırmacı");
    expect(box.textContent).toContain("Ne isteyebilirsin?");
    expect(promptButtons().map((button) => button.textContent)).toEqual([
      "Şu konuyu araştır ve bulduklarını kaynaklarıyla özetle.",
      "Rakiplerin bu konuda ne yaptığına bak.",
      "Bu iki seçeneği karşılaştıran kısa bir rapor hazırla.",
    ]);
    expect(host.textContent).not.toContain("Günaydın.");
  });

  it("fills the composer when an example is clicked and does not send it", async () => {
    seedBotChatDraft(53, "researcher");
    await mount(53);
    await act(async () => promptButtons()[1].click());
    expect(composer().value).toBe("Rakiplerin bu konuda ne yaptığına bak.");
    expect(mocks.apiStream).not.toHaveBeenCalled();
  });

  it("hides the examples of a custom bot", async () => {
    seedBotChatDraft(54, "my-bot");
    await mount(54);
    expect(welcome()?.querySelector("h2")?.textContent).toBe("Muhasebeci");
    expect(welcome()?.textContent).not.toContain("Ne isteyebilirsin?");
    expect(welcome()?.querySelector("img")?.getAttribute("src")).toContain("/yildiz.webp");
  });

  it("changes live when the user picks another bot", async () => {
    seedBotChatDraft(55, "researcher");
    await mount(55);
    expect(welcome()?.getAttribute("data-bot-welcome")).toBe("researcher");
    await act(async () => chip().dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true })));
    await settle();
    const row = Array.from(document.querySelectorAll<HTMLElement>('button[role="option"]')).find((element) => element.textContent?.includes("CODER"));
    expect(row, document.body.textContent ?? "").toBeDefined();
    await act(async () => row!.click());
    await settle();
    expect(welcome()?.getAttribute("data-bot-welcome")).toBe("coder");
    expect(welcome()?.querySelector("h2")?.textContent).toBe("Yazılımcı");
  });

  it("shows the plain welcome when the target is a brand and not a bot", async () => {
    localStorage.setItem(STORED_TARGET_KEY, JSON.stringify({ kind: "brand", brand: "claude" }));
    await mount(56);
    expect(welcome()).toBeNull();
  });
});
