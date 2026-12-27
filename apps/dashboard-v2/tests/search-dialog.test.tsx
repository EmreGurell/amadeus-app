import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SearchDialog, useSearchShortcut, type SearchActionTarget } from "@/components/app/search-dialog";
import type { ChatSession } from "@/lib/api";
import { updateShortcutOverrides } from "@/lib/shortcut-store";

const mocks = vi.hoisted(() => ({ apiJsonWithTimeout: vi.fn(), voiceDictationSupported: false }));
vi.mock("@/lib/api", () => ({ apiJsonWithTimeout: mocks.apiJsonWithTimeout }));
vi.mock("@/hooks/use-voice-dictation-support", () => ({ useVoiceDictationSupported: () => mocks.voiceDictationSupported }));

interface SearchResult {
  id: number;
  title: string;
  created_at: string;
  last_message_at: string;
  last_activity_at?: string;
  match: { kind: "title" | "message"; snippet: string; match_start: number; match_length: number };
}

let root: Root | undefined;
let container: HTMLDivElement;

function session(id: number): ChatSession {
  return {
    id, agent_id: null, brand: "claude", model: null, account_id: null, effort: null, fast: null,
    project_id: null, adhoc_workdir: null, cli_session_id: `session-${id}`, title: `Recent ${id}`,
    created_at: new Date(Date.UTC(2026, 9, id)).toISOString(), parent_session_id: null,
  };
}

function result(id: number, title: string, kind: "title" | "message", snippet: string, start: number, length: number): SearchResult {
  return {
    id, title, created_at: "2026-10-07T10:00:00.000Z", last_message_at: "2026-10-07T10:00:00.000Z",
    match: { kind, snippet, match_start: start, match_length: length },
  };
}

function mountDialog({ sessions = [], onOpenChange = vi.fn(), onSelectAction = vi.fn(() => true), onSelectSession = vi.fn(() => true) }: {
  sessions?: ChatSession[];
  onOpenChange?: (open: boolean) => void;
  onSelectAction?: (target: SearchActionTarget) => boolean;
  onSelectSession?: (sessionId: number) => boolean;
} = {}) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<SearchDialog onOpenChange={onOpenChange} onSelectAction={onSelectAction} onSelectSession={onSelectSession} open sessions={sessions} />));
  return { onOpenChange, onSelectAction, onSelectSession };
}

function setInputValue(input: HTMLInputElement, value: string): void {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set;
  setter?.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

function sendKey(target: EventTarget, key: string): void {
  target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true }));
}

async function waitForSearch(): Promise<void> {
  await act(async () => { await new Promise((resolve) => setTimeout(resolve, 230)); });
}

function ShortcutHarness() {
  const [open, setOpen] = useState(false);
  useSearchShortcut(() => setOpen(true));
  return <SearchDialog onOpenChange={setOpen} onSelectAction={() => true} onSelectSession={() => true} open={open} sessions={[]} />;
}

beforeEach(() => {
  mocks.apiJsonWithTimeout.mockReset().mockResolvedValue([]);
  mocks.voiceDictationSupported = false;
  Object.defineProperty(Element.prototype, "scrollIntoView", { configurable: true, value: vi.fn() });
  vi.stubGlobal("ResizeObserver", class {
    observe() {}
    unobserve() {}
    disconnect() {}
  });
  document.body.innerHTML = "";
});

afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  Reflect.deleteProperty(Element.prototype, "scrollIntoView");
  vi.unstubAllGlobals();
  updateShortcutOverrides({});
  window.localStorage.clear();
});

describe("SearchDialog", () => {
  it("opens with the search field focused and closes with Escape", () => {
    const { onOpenChange } = mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]');
    expect(input).not.toBeNull();
    expect(document.activeElement).toBe(input);
    sendKey(input!, "Escape");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("treats a pasted amadeus:// chat link as navigation, but never a typed one", () => {
    const { onOpenChange } = mountDialog();
    const seen = vi.fn();
    const listener = (event: Event) => seen((event as CustomEvent<string>).detail);
    window.addEventListener("amadeus:deep-link", listener);
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    act(() => setInputValue(input, "amadeus://chat/4"));
    expect(seen).not.toHaveBeenCalled();
    const paste = (text: string) => {
      const event = new Event("paste", { bubbles: true, cancelable: true });
      Object.defineProperty(event, "clipboardData", { value: { getData: () => text } });
      act(() => { input.dispatchEvent(event); });
      return event;
    };
    expect(paste("amadeus://chat/abc").defaultPrevented).toBe(false);
    expect(seen).not.toHaveBeenCalled();
    expect(paste(" amadeus://chat/5 ").defaultPrevented).toBe(true);
    window.removeEventListener("amadeus:deep-link", listener);
    expect(seen).toHaveBeenCalledWith("amadeus://chat/5");
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("labels a recent chat and a search result with the last activity, not the creation", async () => {
    const stamp = (days: number) => new Date(Date.now() - days * 86_400_000).toISOString();
    mountDialog({ sessions: [{ ...session(1), created_at: stamp(30), last_activity_at: stamp(0) }] });
    expect(document.body.textContent).toContain("Bugün");
    mocks.apiJsonWithTimeout.mockResolvedValueOnce([{ ...result(2, "Aktif", "title", "Aktif", 0, 1), created_at: stamp(30), last_message_at: stamp(30), last_activity_at: stamp(0) }]);
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "Aktif"); });
    await waitForSearch();
    expect(document.body.textContent).toContain("Bugün");
  });

  it("debounces requests, cancels older work, and highlights the returned ranges", async () => {
    let resolveFirst!: (results: SearchResult[]) => void;
    let resolveSecond!: (results: SearchResult[]) => void;
    mocks.apiJsonWithTimeout
      .mockImplementationOnce(() => new Promise((resolve) => { resolveFirst = resolve; }))
      .mockImplementationOnce(() => new Promise((resolve) => { resolveSecond = resolve; }));
    mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;

    await act(async () => { setInputValue(input, "old"); });
    await waitForSearch();
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(1);
    const firstSignal = mocks.apiJsonWithTimeout.mock.calls[0][5] as AbortSignal;

    await act(async () => { setInputValue(input, "needle"); });
    expect(firstSignal.aborted).toBe(true);
    await waitForSearch();
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(2);
    expect(mocks.apiJsonWithTimeout.mock.calls[1][2]).toBe("/chat/sessions/search?q=needle&limit=30");
    await act(async () => { resolveSecond([
      result(2, "Other chat", "message", "prefix needle excerpt", 7, 6),
      result(3, "needle notes", "title", "needle notes", 0, 6),
    ]); });
    expect(Array.from(document.querySelectorAll("strong")).map((node) => node.textContent)).toEqual(["needle", "needle", "needle"]);

    await act(async () => { resolveFirst([result(1, "Old result", "title", "Old result", 0, 3)]); });
    expect(document.body.textContent).not.toContain("Old result");
  });

  it("shows five quick actions and at most ten recent sessions for an empty query", () => {
    mountDialog({ sessions: Array.from({ length: 12 }, (_, index) => session(index + 1)) });
    expect(document.body.textContent).toContain("Yeni sohbet");
    expect(document.body.textContent).toContain("Yeni grup sohbeti");
    expect(document.body.textContent).toContain("Otomasyonlar");
    expect(document.body.textContent).toContain("Özelleştir");
    expect(document.body.textContent).toContain("Ayarlar");
    expect(document.body.textContent).toContain("Eylemler");
    expect(document.body.textContent).toContain("Son sohbetler");
    expect(document.querySelectorAll('[role="option"]')).toHaveLength(15);
    expect(document.body.textContent).toContain("Recent 12");
    expect(document.body.textContent).toContain("Recent 3");
    expect(document.body.textContent).not.toContain("Recent 2");
    expect(mocks.apiJsonWithTimeout).not.toHaveBeenCalled();
  });

  it("opens the selected chat with arrow keys and Enter", async () => {
    const chooseSession = vi.fn(() => true);
    mocks.apiJsonWithTimeout.mockResolvedValue([
      result(7, "First match", "title", "First match", 0, 5),
      result(8, "Second match", "title", "Second match", 0, 6),
    ]);
    mountDialog({ onSelectSession: chooseSession });
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "match"); });
    await waitForSearch();
    await act(async () => { sendKey(input, "ArrowDown"); });
    await act(async () => { sendKey(input, "ArrowUp"); });
    await act(async () => { sendKey(input, "ArrowDown"); });
    await act(async () => { sendKey(input, "Enter"); });
    expect(chooseSession).toHaveBeenCalledWith(8);
  });

  it("shows no-results and error states", async () => {
    mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "missing"); });
    await waitForSearch();
    expect(document.body.textContent).toContain("Sonuç bulunamadı");

    await act(async () => { mocks.apiJsonWithTimeout.mockRejectedValueOnce(new Error("unavailable")); });
    await act(async () => { setInputValue(input, "failure"); });
    await waitForSearch();
    expect(document.body.textContent).toContain("Arama yapılamadı.");
  });

  it("opens from the Meta+K shortcut", async () => {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    act(() => root?.render(<ShortcutHarness />));
    await act(async () => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "k", metaKey: true, bubbles: true })); });
    expect(document.querySelector('[role="dialog"]')).not.toBeNull();
    expect(document.activeElement).toBe(document.querySelector('input[aria-label="Sohbetlerde ara"]'));
  });

  it("starts a new chat and closes only when navigation is approved", () => {
    const onOpenChange = vi.fn();
    const onSelectAction = vi.fn(() => true);
    mountDialog({ onOpenChange, onSelectAction });
    const newChat = Array.from(document.querySelectorAll("[role=option]")).find((option) => option.textContent?.includes("Yeni sohbet"));
    newChat?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "route", route: { page: "chat", sessionId: null } });
    expect(onOpenChange).toHaveBeenCalledWith(false);
  });

  it("routes the Yeni proje action to the project creation dialog", async () => {
    const onSelectAction = vi.fn(() => true);
    mountDialog({ onSelectAction });
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "Yeni proje"); });
    const action = Array.from(document.querySelectorAll('[role="option"]')).find((option) => option.textContent?.includes("Yeni proje"));
    action?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "new-project" });
  });

  it("filters Turkish action labels and group names before chat results, then selects a destination with Enter", async () => {
    const onSelectAction = vi.fn(() => true);
    mocks.apiJsonWithTimeout.mockResolvedValue([result(7, "Kullanım sohbeti", "title", "Kullanım sohbeti", 0, 3)]);
    mountDialog({ onSelectAction });
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "kul"); });
    await waitForSearch();

    const options = Array.from(document.querySelectorAll('[role="option"]'));
    expect(options[0]?.textContent).toContain("KullanımAyarlar");
    expect(options[1]?.textContent).toContain("Kullanım sohbeti");
    expect(document.querySelector("strong")?.textContent).toBe("Kul");
    await act(async () => { sendKey(input, "Enter"); });
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "settings", section: "usage" });
  });

  it("matches each Ayarlar section through its group name", async () => {
    mocks.voiceDictationSupported = true;
    mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "ayar"); });
    await waitForSearch();

    const options = Array.from(document.querySelectorAll('[role="option"]'));
    expect(options.map((option) => option.textContent?.trim())).toEqual([
      "GenelAyarlar", "SağlayıcılarAyarlar", "KullanımAyarlar", "CihazlarAyarlar",
      "GörünümAyarlar", "BildirimlerAyarlar", "KısayollarAyarlar", "SunucularAyarlar", "GüvenlikAyarlar", "SesAyarlar",
    ]);
    expect(document.querySelectorAll("strong")).toHaveLength(10);
    expect(document.querySelectorAll("strong")[0]?.textContent).toBe("Ayar");
  });

  it("uses Turkish dotted and dotless I when matching actions", async () => {
    mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "I"); });
    expect(Array.from(document.querySelectorAll('[role="option"]')).map((option) => option.textContent)).toContain("KullanımAyarlar");
    expect(Array.from(document.querySelectorAll('[role="option"]')).map((option) => option.textContent)).not.toContain("Yeni sohbet⌘ N");

    await act(async () => { setInputValue(input, "İ"); });
    const labels = Array.from(document.querySelectorAll('[role="option"]')).map((option) => option.textContent);
    expect(labels).toContain("Yeni sohbet⌘ N");
    expect(labels).not.toContain("KullanımAyarlar");
  });

  it("shows Ses only when dictation is supported", async () => {
    mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "ayar"); });
    await waitForSearch();
    expect(document.body.textContent).not.toContain("Ses");

    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    mocks.voiceDictationSupported = true;
    mountDialog();
    const supportedInput = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(supportedInput, "ayar"); });
    await waitForSearch();
    expect(Array.from(document.querySelectorAll('[role="option"]')).map((option) => option.textContent)).toContain("SesAyarlar");
  });

  it("routes the new group action through the group-new route", async () => {
    const onSelectAction = vi.fn(() => true);
    mountDialog({ onSelectAction });
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "grup"); });
    await act(async () => { sendKey(input, "ArrowDown"); });
    await act(async () => { sendKey(input, "Enter"); });
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "route", route: { page: "group-new" } });
  });

  it("offers the shortcut actions with their current keys and runs them", async () => {
    const { onSelectAction } = mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "kısayol"); });
    const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]')).find((node) => node.textContent?.startsWith("Kısayolları göster"))!;
    expect(option.querySelector("[data-action-shortcut]")!.textContent).toBe("⌘ /");
    await act(async () => { option.click(); });
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "shortcut", id: "shortcut-help" });

    await act(async () => { setInputValue(input, "terminal"); });
    expect(Array.from(document.querySelectorAll('[role="option"]')).map((node) => node.textContent)).toContain("Terminali aç/kapat⌃ `");
  });

  it("shows the keys as they are bound now, and no keys for a disabled shortcut", async () => {
    updateShortcutOverrides({ "new-chat": "Meta+j", "toggle-sidebar": null });
    mountDialog();
    const labels = () => Array.from(document.querySelectorAll('[role="option"]')).map((node) => node.textContent);
    expect(labels()).toContain("Yeni sohbet⌘ J");
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "sol panel"); });
    expect(labels()).toContain("Sol paneli aç/kapat");
  });

  it("names the search key in the footer from the current binding", async () => {
    updateShortcutOverrides({ search: "Meta+j" });
    mountDialog();
    expect(document.querySelector('[aria-label="Klavye kısayolları"]')!.textContent).toContain("JAra");
    await act(async () => { updateShortcutOverrides({ search: null }); });
    expect(document.querySelector('[aria-label="Klavye kısayolları"]')!.textContent).not.toContain("Ara");
  });

  it("offers the attention list with its keys and runs it", async () => {
    const { onSelectAction } = mountDialog();
    const input = document.querySelector<HTMLInputElement>('input[aria-label="Sohbetlerde ara"]')!;
    await act(async () => { setInputValue(input, "dikkat"); });
    const option = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]')).find((node) => node.textContent?.startsWith("Dikkat gerektirenler"))!;
    expect(option.querySelector("[data-action-shortcut]")!.textContent).toBe("⇧ ⌘ I");
    await act(async () => { option.click(); });
    expect(onSelectAction).toHaveBeenCalledWith({ kind: "shortcut", id: "attention" });
  });
});
