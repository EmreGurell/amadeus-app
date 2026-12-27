// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatMessages } from "@/components/app/chat-messages";
import type { AssistantIdentity } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { AttachmentEnvContext } from "@/lib/attachment-env";
import { projectJournalRows } from "@/lib/chat-journal-read";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type StreamEvent, type TranscriptItem, type TranscriptState } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), fetch: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
}));

// H7.3c-2: the files the model hands to the person (SendFileToUser) are a card of their own under the turn that sent them.

const AT = "2026-12-10T10:05:00Z";
const CLOCK = new Intl.DateTimeFormat("tr-TR", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(AT));
const PDF = "p".repeat(32);
const PNG = "i".repeat(32);
const FILES = [
  { attachment_id: PDF, name: "rapor.pdf", mime: "application/pdf", size: 2048 },
  { attachment_id: PNG, name: "grafik.png", mime: "image/png", size: 3 * 1024 * 1024 },
];
const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });
const sent = (fields: object = {}): StreamEvent => ({ type: "user_file", id: "fil_1", caption: "Haftalık rapor", at: AT, files: FILES, ...fields });

function fileTurn(): TranscriptState {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "raporla" });
  state = event(state, "turn:t1:1", { type: "text", delta: "Hazırlıyorum" });
  return event(state, "turn:t1:2", sent());
}

let root: Root | undefined;
let container: HTMLDivElement;
beforeEach(() => {
  mocks.invoke.mockReset().mockResolvedValue({ status: 200, path: null, message: null });
  mocks.fetch.mockReset();
  vi.stubGlobal("fetch", mocks.fetch);
});
afterEach(async () => {
  if (root) await act(async () => root?.unmount());
  root = undefined;
  document.body.innerHTML = "";
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function render(items: TranscriptItem[], { live = false, env = "local", assistant = { label: "Bot" } as AssistantIdentity } = {}) {
  const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;
  if (!root) {
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
  }
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<AttachmentEnvContext.Provider value={env}><ChatMessages items={items} loading={false} sending={live}
    approvalPending={[]} assistant={assistant} canRetry canEditMessages decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} onForkBranch={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} /></AttachmentEnvContext.Provider>));
}
const cards = () => [...container.querySelectorAll<HTMLElement>("[data-user-file]")];
const rows = () => [...container.querySelectorAll<HTMLElement>("[data-user-file-row]")];
const ACTIONS: Record<string, string> = { "Aç": "dosyasını aç", "İndir": "dosyasını indir" };
const button = (label: string, row = 0) => [...(rows()[row]?.querySelectorAll("button") ?? [])]
  .find((entry) => entry.getAttribute("aria-label")?.endsWith(ACTIONS[label]!));
const click = async (label: string, row = 0) => {
  const target = button(label, row);
  expect(target, label).toBeDefined();
  await act(async () => { target!.click(); });
};
const commands = () => mocks.invoke.mock.calls.map(([command]) => command as string);

describe("user file card", () => {
  it.each(["claude", "codex", "openrouter"])("shows a live %s turn's files with name, type, size, caption and time", (brand) => {
    render(fileTurn().items, { live: true, assistant: { label: "Bot", brand } as AssistantIdentity });
    expect(cards()).toHaveLength(1);
    expect(cards()[0]!.textContent).toContain("Haftalık rapor");
    expect(cards()[0]!.querySelector("time")?.textContent).toBe(CLOCK);
    expect(rows()[0]!.querySelector("[data-user-file-name]")?.textContent).toBe("rapor.pdf");
    expect(rows()[0]!.textContent).toContain("PDF · 2 KB");
    // A picture is the picture itself: no name, size or frame around it.
    expect(rows()[1]!.textContent).toBe("");
    expect(rows()[1]!.querySelector("img")?.getAttribute("alt")).toBe("grafik.png");
    expect(rows()[0]!.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
    expect(button("Aç")!.getAttribute("aria-label")).toBe("rapor.pdf dosyasını aç");
    expect(button("İndir")!.getAttribute("aria-label")).toBe("rapor.pdf dosyasını indir");
    expect(container.textContent).toContain("Hazırlıyorum");
    // Drawing the card reads nothing by itself but the picture's preview.
    expect(mocks.invoke).not.toHaveBeenCalled();
    expect(mocks.fetch).not.toHaveBeenCalled();
  });

  it("shows the same card after the chat is loaded from its saved rows, and from the journal", () => {
    const finished = event(fileTurn(), "turn:t1:3", { type: "done" });
    render(fromWire(JSON.parse(JSON.stringify(toWire(finished.items)))));
    const saved = cards().map((card) => card.textContent);
    expect(saved).toHaveLength(1);
    expect(saved[0]).toContain("rapor.pdf");
    render(fromWire(projectJournalRows([{ epoch: 1, seq: 1, kind: "item", item_id: "turn:t1:2", revision: 1, turn_id: "t1",
      data: { type: "fast_warning", status: "completed", text: "Dosya gönderildi: rapor.pdf (2 KB) - Haftalık rapor",
        file_id: "fil_1", files: FILES, caption: "Haftalık rapor", at: AT } }])));
    expect(cards().map((card) => card.textContent)).toEqual(saved);
    expect(container.textContent).not.toContain("Dosya gönderildi:");
  });

  it("keeps files and notices in the order they were sent, with their turn", () => {
    let state = event(fileTurn(), "turn:t1:3", { type: "user_notice", id: "ntc_1", message: "Testler geçti" });
    state = event(state, "turn:t1:4", sent({ id: "fil_2", caption: "İkinci gönderim", files: [{ ...FILES[0], attachment_id: "q".repeat(32) }] }));
    state = event(state, "turn:t1:5", { type: "done" });
    state = transcriptReducer(state, { type: "user", id: "m2", text: "ikinci istek" });
    render(state.items);
    const text = container.textContent!;
    const places = ["Haftalık rapor", "Testler geçti", "İkinci gönderim", "ikinci istek"].map((part) => text.indexOf(part));
    expect(places.every((place) => place >= 0)).toBe(true);
    expect(places).toEqual([...places].sort((a, b) => a - b));
  });

  it("draws names and the caption as plain text, without invisible characters, and cuts a long name in the middle", () => {
    const state = event(emptyTranscript, "f1", sent({ caption: "<b>kalın</b> **yıldız** [x](http://example.com) son\u{202E}tser", files: [
      { ...FILES[0], name: "fatura\u{202E}fdp.sh" }, { ...FILES[0], attachment_id: "q".repeat(32), name: `<i>${"uzun".repeat(80)}<i>.pdf` }] }));
    render(state.items);
    expect(cards()[0]!.textContent).toContain("<b>kalın</b> **yıldız** [x](http://example.com) sontser");
    expect(cards()[0]!.querySelector("b, i, strong, a")).toBeNull();
    const [bidi, long] = rows().map((row) => row.querySelector("[data-user-file-name]")!.textContent!);
    expect(bidi).toBe("faturafdp.sh");
    expect([...long!].length).toBeLessThanOrEqual(48);
    expect(long).toContain("…");
    expect(long!.endsWith(".pdf")).toBe(true);
    expect(container.innerHTML).not.toContain("\u{202E}");
  });

  it("opens a file through attachment_open on the chat's server, under its clean name", async () => {
    const state = event(emptyTranscript, "f1", sent({ files: [{ ...FILES[0], name: "fatura\u{202E}fdp.txt", mime: "text/plain" }] }));
    render(state.items, { env: "srv1" });
    await click("Aç");
    expect(mocks.invoke.mock.calls).toEqual([["attachment_open", { id: PDF, name: "faturafdp.txt", target: "srv1" }]]);
  });

  it("downloads through save_download and says under which name the file was saved", async () => {
    mocks.fetch.mockResolvedValue({ ok: true, status: 200, arrayBuffer: async () => new Uint8Array([1, 2, 3]).buffer });
    mocks.invoke.mockResolvedValue("/gizli/yol/rapor (1).pdf");
    render(fileTurn().items, { env: "srv1" });
    await click("İndir");
    expect(mocks.fetch).toHaveBeenCalledWith(`amadeus-attachment://localhost/${PDF}?target=srv1`);
    expect(mocks.invoke.mock.calls).toEqual([["save_download", new Uint8Array([1, 2, 3]), { headers: { "x-amadeus-file-name": "rapor.pdf" } }]]);
    expect(rows()[0]!.querySelector('[role="status"]')?.textContent).toBe("İndirildi: rapor (1).pdf");
    expect(container.textContent).not.toContain("/gizli/yol");
  });

  it.each([["rapor.html", "text/plain; charset=utf-8"], ["RAPOR.HTML. ", "text/plain"], ["sayfa.html.txt", "text/plain"],
    ["kur.command", "text/plain"], ["rapor.txt", "text/html"], ["arac.py", "text/plain"], ["arac.ts", "text/plain"],
    ["main.go", "text/plain"], ["Makefile", "text/plain"], ["rapor.pdf", "text/plain"]])("%s (%s) is only downloaded, never opened", async (name, mime) => {
    mocks.fetch.mockResolvedValue({ ok: true, status: 200, arrayBuffer: async () => new Uint8Array([1]).buffer });
    render(event(emptyTranscript, "f1", sent({ files: [{ ...FILES[0], name, mime }, FILES[1]] })).items);
    expect(button("Aç")).toBeUndefined();
    expect(rows()[0]!.textContent).toContain("Güvenlik için doğrudan açılmaz");
    // The other file of the delivery is as it was.
    expect(button("İndir", 1)).toBeDefined();
    expect(rows()[1]!.textContent).not.toContain("Güvenlik için");
    await click("İndir");
    expect(commands()).toEqual(["save_download"]);
  });

  it("an svg has neither a preview nor an open button, also when it claims to be a picture", () => {
    render(event(emptyTranscript, "f1", sent({ files: [{ ...FILES[1], name: "logo.svg", mime: "image/svg+xml" },
      { ...FILES[1], attachment_id: "s".repeat(32), name: "logo.svg", mime: "image/png" },
      { ...FILES[1], attachment_id: "t".repeat(32), name: "tarama.tiff", mime: "image/tiff" }] })).items);
    expect(rows()).toHaveLength(3);
    expect(container.querySelector("img")).toBeNull();
    expect([0, 1, 2].map((row) => Boolean(button("Aç", row)))).toEqual([false, false, false]);
    expect([0, 1, 2].map((row) => Boolean(button("İndir", row)))).toEqual([true, true, true]);
  });

  it.each([["../../.zshrc", ".zshrc"], ["..", "dosya"], ["a\\b/..rapor.pdf", ".rapor.pdf"]])("saves %s without its path", async (name, safe) => {
    mocks.fetch.mockResolvedValue({ ok: true, status: 200, arrayBuffer: async () => new Uint8Array([1]).buffer });
    render(event(emptyTranscript, "f1", sent({ files: [{ ...FILES[0], name }] })).items);
    await click("İndir");
    expect(mocks.invoke.mock.calls).toEqual([["save_download", new Uint8Array([1]), { headers: { "x-amadeus-file-name": safe } }]]);
  });

  it("opens a file without its path", async () => {
    render(event(emptyTranscript, "f1", sent({ files: [{ ...FILES[0], name: "a\\b/..rapor.pdf" }] })).items);
    await click("Aç");
    expect(mocks.invoke.mock.calls).toEqual([["attachment_open", { id: PDF, name: ".rapor.pdf" }]]);
  });

  it("a second click while the first still runs does nothing", async () => {
    let finish!: (value: unknown) => void;
    mocks.invoke.mockReturnValue(new Promise((resolve) => { finish = resolve; }));
    render(fileTurn().items);
    await click("Aç");
    expect(button("Aç")!.disabled).toBe(true);
    expect(button("İndir")!.disabled).toBe(true);
    await act(async () => { button("Aç")!.click(); });
    expect(mocks.invoke).toHaveBeenCalledTimes(1);
    await act(async () => finish({ status: 200, path: null, message: null }));
    expect(button("Aç")!.disabled).toBe(false);
  });

  it.each(["Aç", "İndir"])("a file that is gone (404 on %s) says so and keeps the other files as they are", async (label) => {
    mocks.invoke.mockResolvedValue({ status: 404, path: null, message: "HTTP 404: yok" });
    mocks.fetch.mockResolvedValue({ ok: false, status: 404 });
    render(fileTurn().items);
    await click(label);
    expect(rows()[0]!.textContent).toContain("rapor.pdf");
    expect(rows()[0]!.textContent).toContain("Dosya artık yok");
    expect(rows()[0]!.querySelector("button")).toBeNull();
    expect(button("İndir", 1)).toBeDefined();
    expect(commands()).not.toContain("save_download");
  });

  it("another failure is a short message, and the file can be tried again", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.invoke.mockRejectedValueOnce("Ek açılamadı");
    mocks.fetch.mockResolvedValue({ ok: false, status: 502 });
    render(fileTurn().items);
    await click("Aç");
    expect(rows()[0]!.querySelector('[role="status"]')?.textContent).toBe("Dosya açılamadı");
    await click("İndir");
    expect(rows()[0]!.querySelector('[role="status"]')?.textContent).toBe("Dosya indirilemedi");
    expect(commands()).toEqual(["attachment_open"]);
    await click("Aç");
    expect(rows()[0]!.querySelector('[role="status"]')).toBeNull();
  });

  it("previews a picture over the app's own attachment address; other types have none", async () => {
    render(fileTurn().items, { env: "srv1" });
    const image = rows()[1]!.querySelector("img")!;
    expect(image.getAttribute("src")).toBe(`amadeus-attachment://localhost/${PNG}?target=srv1`);
    expect(rows()[0]!.querySelector("img")).toBeNull();
    // It opens large in the dialog the other pictures of a chat use.
    await act(async () => { image.closest("button")!.click(); });
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("grafik.png görsel önizlemesi");
  });

  it.each([[404, "Dosya artık yok"], [502, "Görsel · 3 MB"]])("a preview that does not load asks for the file's state (%i)", async (status, text) => {
    mocks.invoke.mockResolvedValue({ status, path: null, message: null });
    render(fileTurn().items);
    await act(async () => { rows()[1]!.querySelector("img")!.dispatchEvent(new Event("error")); });
    expect(commands()).toEqual(["attachment_status"]);
    expect(rows()[1]!.textContent).toContain(text);
    expect(rows()[1]!.querySelector("img")).toBeNull();
    expect(Boolean(button("Aç", 1))).toBe(status !== 404);
  });

  describe("sound and video", () => {
    const SOUND = { attachment_id: "a".repeat(32), name: "ses.mp3", mime: "audio/mpeg", size: 2048 };
    const VIDEO = { attachment_id: "v".repeat(32), name: "kayit.mp4", mime: "video/mp4", size: 4096 };
    const press = async (label: string) => act(async () => { container.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!.click(); });
    let play: ReturnType<typeof vi.spyOn>;
    beforeEach(() => {
      play = vi.spyOn(HTMLMediaElement.prototype, "play").mockResolvedValue(undefined);
      vi.spyOn(HTMLMediaElement.prototype, "pause").mockImplementation(() => {});
      URL.createObjectURL = vi.fn(() => "blob:medya"); URL.revokeObjectURL = vi.fn();
      mocks.fetch.mockResolvedValue({ ok: true, status: 200, arrayBuffer: async () => new Uint8Array([1]).buffer });
    });

    it("a sound is a player that reads the file when it is played, and starts by itself once it is there", async () => {
      render(event(emptyTranscript, "f1", sent({ files: [SOUND] })).items, { env: "srv1" });
      expect(container.querySelector("audio")).toBeNull();
      expect(mocks.fetch).not.toHaveBeenCalled();
      await press("ses.mp3 sesini çal");
      expect(mocks.fetch).toHaveBeenCalledWith(`amadeus-attachment://localhost/${SOUND.attachment_id}?target=srv1`, { signal: expect.any(AbortSignal) });
      const audio = container.querySelector("audio")!;
      expect(audio.getAttribute("src")).toBe("blob:medya");
      Object.defineProperty(audio, "duration", { value: 65 });
      await act(async () => { audio.dispatchEvent(new Event("loadedmetadata")); });
      expect(play).toHaveBeenCalledTimes(1);
      expect(rows()[0]!.textContent).toContain("1:05");
      await act(async () => { audio.dispatchEvent(new Event("play")); });
      expect(container.querySelector('button[aria-label="ses.mp3 sesini duraklat"]')).not.toBeNull();
    });

    it("a read that is still running stops when the chat is left", async () => {
      mocks.fetch.mockReturnValue(new Promise(() => {}));
      render(event(emptyTranscript, "f1", sent({ files: [SOUND] })).items);
      await press("ses.mp3 sesini çal");
      const { signal } = mocks.fetch.mock.calls[0]![1] as { signal: AbortSignal };
      expect(signal.aborted).toBe(false);
      await act(async () => root!.unmount());
      root = undefined;
      expect(signal.aborted).toBe(true);
    });

    it("a video is a video with its controls", async () => {
      render(event(emptyTranscript, "f1", sent({ files: [VIDEO] })).items);
      await press("kayit.mp4 videosunu yükle");
      expect(container.querySelector("video")!.controls).toBe(true);
    });

    it("one that cannot be played here is a file to open and save", async () => {
      render(event(emptyTranscript, "f1", sent({ files: [VIDEO] })).items);
      await press("kayit.mp4 videosunu yükle");
      await act(async () => { container.querySelector("video")!.dispatchEvent(new Event("error")); });
      expect(container.querySelector("video")).toBeNull();
      expect(rows()[0]!.textContent).toContain("Bu video burada oynatılamıyor");
      expect(button("Aç")).toBeDefined();
      expect(button("İndir")).toBeDefined();
    });

    it("one that is gone says so", async () => {
      mocks.fetch.mockResolvedValue({ ok: false, status: 404 });
      render(event(emptyTranscript, "f1", sent({ files: [SOUND] })).items);
      await press("ses.mp3 sesini çal");
      expect(rows()[0]!.textContent).toContain("Dosya artık yok");
    });
  });

  it("an id that is none has no preview, and stored rows that are damaged do not break the chat", () => {
    const row = (kind: string, rest: object) => ({ kind, text: null, tool: null, input: null, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null, ...rest });
    render(fromWire([row("text", { id: "t1", text: "Hazırlıyorum" }),
      row("user_file", { id: "f1", input: { file_id: "fil_1", caption: {}, at: 5 }, attachments: [null, { id: 5 },
        { id: "../../etc", name: "a.png", kind: "image", mime: "image/png", size: 1 }] }),
      row("user_file", { id: "f2", attachments: [] })] as never));
    expect(cards()).toHaveLength(1);
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.querySelector("img")).toBeNull();
    // Also for an item that did not come through fromWire.
    for (const attachments of [undefined, null, {}, "x", [null, { id: "a" }, { id: 5, name: "a" }]]) {
      render([{ id: "t1", kind: "text", text: "Hazırlıyorum" }, { id: "f1", kind: "user_file", attachments, caption: [] }] as never);
      expect(cards()).toHaveLength(0);
      expect(container.textContent).toContain("Hazırlıyorum");
    }
  });

  it("a turn that holds only files draws no empty answer, and still shows that the model is thinking", () => {
    const state = event(transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "raporla" }), "f1", sent());
    render(state.items);
    expect(cards()).toHaveLength(1);
    expect(container.textContent).not.toContain("Bot");
    render(state.items, { live: true });
    expect(cards()).toHaveLength(1);
    expect(container.querySelector("[data-turn-working]")?.textContent).toContain("Düşünüyor");
  });
});
