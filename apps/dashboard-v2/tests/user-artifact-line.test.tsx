// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ChatMessages } from "@/components/app/chat-messages";
import type { AssistantIdentity } from "@/components/app/message-parts";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { artifactDocument } from "@/lib/artifact-frame";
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

// H7.3d-2: a page the model shows the person (Artifact) is a row of its own under the turn that made it, and opens in a
// panel that keeps it apart from the app.

const AT = "2026-12-10T10:05:00Z";
const CLOCK = new Intl.DateTimeFormat("tr-TR", { hour: "2-digit", minute: "2-digit", hourCycle: "h23" }).format(new Date(AT));
const ART = "art_0123456789abcdef";
const OTHER = "art_fedcba9876543210";
const PAGE = (version: number) => String(version).padStart(32, "a");
const event = (state: TranscriptState, id: string, e: StreamEvent) => transcriptReducer(state, { type: "event", id, event: e });
const shown = (version = 1, fields: object = {}): StreamEvent => ({ type: "user_artifact", id: `uar_${version}`, artifact_id: ART, version,
  title: "Satış raporu", attachment_id: PAGE(version), size: 2048, at: AT, ...fields });

function pageTurn(...events: StreamEvent[]): TranscriptState {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "m1", text: "raporla" });
  state = event(state, "turn:t1:1", { type: "text", delta: "Hazırlıyorum" });
  (events.length ? events : [shown()]).forEach((e, index) => { state = event(state, `turn:t1:${index + 2}`, e); });
  return state;
}
const served = (body: string | Uint8Array, status = 200) => {
  const bytes = typeof body === "string" ? new TextEncoder().encode(body) : body;
  return { ok: status === 200, status, arrayBuffer: async () => bytes.slice().buffer };
};

let root: Root | undefined;
let container: HTMLDivElement;
beforeEach(() => {
  mocks.invoke.mockReset().mockResolvedValue("/gizli/yol/Satış raporu.html");
  mocks.fetch.mockReset().mockResolvedValue(served("<h1>Satış</h1>"));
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
const rows = () => [...container.querySelectorAll<HTMLElement>("[data-user-artifact]")];
const panel = () => document.querySelector<HTMLElement>('[role="dialog"]');
const frame = () => document.querySelector("iframe");
const buttonIn = (parent: Element | null | undefined, label: string) =>
  [...(parent?.querySelectorAll("button") ?? [])].find((entry) => entry.textContent === label);
const click = async (parent: Element | null | undefined, label: string) => {
  const target = buttonIn(parent, label);
  expect(target, label).toBeDefined();
  await act(async () => { target!.click(); });
};
const show = async (row = 0) => {
  await click(rows()[row], "Göster");
  await act(async () => { await new Promise((resolve) => setTimeout(resolve)); });
};

describe("artifact row", () => {
  it.each(["claude", "codex", "openrouter"])("shows a live %s turn's page with title, version, size and time, reading nothing", (brand) => {
    render(pageTurn().items, { live: true, assistant: { label: "Bot", brand } as AssistantIdentity });
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.querySelector("[data-user-artifact-title]")?.textContent).toBe("Satış raporu");
    expect(rows()[0]!.textContent).toContain("sürüm 1 · 2 KB");
    expect(rows()[0]!.querySelector("time")?.textContent).toBe(CLOCK);
    expect(rows()[0]!.querySelector("svg")?.getAttribute("aria-hidden")).toBe("true");
    expect(buttonIn(rows()[0], "Göster")!.getAttribute("aria-label")).toBe("Satış raporu sayfasını göster, sürüm 1");
    expect(buttonIn(rows()[0], "İndir")!.getAttribute("aria-label")).toBe("Satış raporu sayfasını indir, sürüm 1");
    expect(container.textContent).toContain("Hazırlıyorum");
    expect(mocks.fetch).not.toHaveBeenCalled();
    expect(frame()).toBeNull();
  });

  it("shows the same row after the chat is loaded from its saved rows, and from the journal", () => {
    render(fromWire(JSON.parse(JSON.stringify(toWire(event(pageTurn(), "turn:t1:3", { type: "done" }).items)))));
    const saved = rows().map((row) => row.textContent);
    expect(saved).toHaveLength(1);
    render(fromWire(projectJournalRows([{ epoch: 1, seq: 1, kind: "item", item_id: "turn:t1:2", revision: 1, turn_id: "t1",
      data: { type: "fast_warning", status: "completed", text: "Artifact hazır: Satış raporu (sürüm 1)", title: "Satış raporu",
        artifact_id: ART, version: 1, publish_id: "uar_1", attachment_id: PAGE(1), size: 2048, at: AT } }])));
    expect(rows().map((row) => row.textContent)).toEqual(saved);
    expect(container.textContent).not.toContain("Artifact hazır");
  });

  it("keeps an older version where it is, marked as old; another page is not touched", () => {
    render(pageTurn(shown(1), shown(1, { id: "uar_o", artifact_id: OTHER, title: "Başka", attachment_id: "b".repeat(32) })).items);
    expect(rows().map((row) => row.textContent!.includes("eski sürüm"))).toEqual([false, false]);
    // The new version came in a later turn.
    let state = pageTurn(shown(1), shown(1, { id: "uar_o", artifact_id: OTHER, title: "Başka", attachment_id: "b".repeat(32) }));
    state = transcriptReducer(state, { type: "user", id: "m2", text: "düzelt" });
    state = event(state, "turn:t2:1", shown(2));
    render(state.items);
    expect(rows().map((row) => row.textContent!.includes("eski sürüm"))).toEqual([true, false, false]);
    expect(rows()[0]!.textContent).toContain("sürüm 1 · eski sürüm · 2 KB");
    expect(rows()[0]!.querySelector("[data-user-artifact-title]")!.className).toContain("text-text-dim");
    expect(rows()[2]!.querySelector("[data-user-artifact-title]")!.className).not.toContain("text-text-dim");
    expect(buttonIn(rows()[0], "Göster")).toBeDefined();
  });

  it("every row opens its own version", async () => {
    render(pageTurn(shown(1), shown(2)).items, { env: "srv1" });
    await show(0);
    expect(mocks.fetch.mock.calls).toEqual([[`amadeus-attachment://localhost/${PAGE(1)}?target=srv1`]]);
    expect(panel()!.textContent).toContain("sürüm 1");
    await click(panel(), "Kapat");
    expect(panel()).toBeNull();
    expect(frame()).toBeNull();
    await show(1);
    expect(mocks.fetch.mock.calls[1]).toEqual([`amadeus-attachment://localhost/${PAGE(2)}?target=srv1`]);
    expect(panel()!.textContent).toContain("sürüm 2");
  });

  it("draws the title as plain text without invisible characters", async () => {
    render(pageTurn(shown(1, { title: "<b>kalın</b> **yıldız** son\u{202E}tser" })).items);
    expect(rows()[0]!.querySelector("[data-user-artifact-title]")!.textContent).toBe("<b>kalın</b> **yıldız** sontser");
    expect(rows()[0]!.querySelector("b, strong")).toBeNull();
    await show();
    expect(panel()!.textContent).toContain("<b>kalın</b> **yıldız** sontser");
    expect(panel()!.querySelector("b, strong")).toBeNull();
    expect(document.body.innerHTML).not.toContain("\u{202E}");
  });

  it("downloads the page as <title>.html and says under which name it was saved", async () => {
    render(pageTurn(shown(1, { title: "Satış 10/12 ../\u{202E}x" })).items, { env: "srv1" });
    await click(rows()[0], "İndir");
    expect(mocks.fetch).toHaveBeenCalledWith(`amadeus-attachment://localhost/${PAGE(1)}?target=srv1`);
    expect(mocks.invoke.mock.calls).toEqual([["save_download", Uint8Array.from(new TextEncoder().encode("<h1>Satış</h1>")),
      { headers: { "x-amadeus-file-name": encodeURIComponent("Satış 10_12 ._x.html") } }]]);
    expect(rows()[0]!.querySelector('[role="status"]')?.textContent).toBe("İndirildi: Satış raporu.html");
    expect(container.textContent).not.toContain("/gizli/yol");
    expect(frame()).toBeNull();
  });

  it("a download that fails says so and can be tried again; one that finds no page says the page is gone", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.fetch.mockResolvedValueOnce(served("", 502)).mockResolvedValueOnce(served("", 404));
    render(pageTurn().items);
    await click(rows()[0], "İndir");
    expect(rows()[0]!.querySelector('[role="status"]')?.textContent).toBe("Sayfa indirilemedi");
    await click(rows()[0], "İndir");
    expect(rows()[0]!.textContent).toContain("Sayfa artık yok");
    expect(rows()[0]!.querySelector("button")).toBeNull();
    expect(mocks.invoke).not.toHaveBeenCalled();
  });

  it("a stored row without its page keeps its title and has nothing to open; damaged rows do not break the chat", () => {
    const row = (kind: string, rest: object) => ({ kind, text: null, tool: null, input: null, output: null, is_error: null,
      cost_usd: null, input_tokens: null, output_tokens: null, ...rest });
    render(fromWire([row("text", { id: "t1", text: "Hazırlıyorum" }),
      row("user_artifact", { id: "a1", input: { artifact_id: ART, version: 999, title: "Rapor" }, attachments: [{ id: PAGE(1), name: "r.html", kind: "text", mime: "text/html", size: 5 }] }),
      row("user_artifact", { id: "a2", input: 5, attachments: "x" })] as never));
    expect(rows()).toHaveLength(1);
    expect(rows()[0]!.textContent).toContain("Rapor");
    expect(rows()[0]!.textContent).toContain("Açılacak sayfa yok");
    expect(rows()[0]!.querySelector("button")).toBeNull();
    expect(container.textContent).toContain("Hazırlıyorum");
    for (const damaged of [{ attachments: null, title: {} }, { attachments: [null], title: 5, version: "2" }, {}]) {
      render([{ id: "t1", kind: "text", text: "Hazırlıyorum" }, { id: "a1", kind: "user_artifact", ...damaged }] as never);
      expect(rows()).toHaveLength(0);
      expect(container.textContent).toContain("Hazırlıyorum");
    }
  });
});

describe("artifact panel", () => {
  it("shows the page in a frame that may run scripts and nothing else", async () => {
    const page = "<h1>Satış</h1><script>parent.x = 1</script>";
    mocks.fetch.mockResolvedValue(served(page));
    render(pageTurn().items);
    await show();
    const attributes = Object.fromEntries([...frame()!.attributes].map(({ name, value }) => [name, value]));
    expect(attributes).toMatchObject({ sandbox: "allow-scripts", allow: "", referrerpolicy: "no-referrer", title: "Satış raporu" });
    expect(attributes.srcdoc).toBe(artifactDocument(page));
    expect(attributes.srcdoc!.startsWith('<meta http-equiv="Content-Security-Policy" content="default-src \'none\'')).toBe(true);
    expect(Object.keys(attributes).filter((name) => !["class", "sandbox", "allow", "referrerpolicy", "title", "srcdoc"].includes(name))).toEqual([]);
    // Nothing of the page is in the app's own document.
    expect(document.querySelector("h1, script")).toBeNull();
    expect(panel()!.getAttribute("aria-labelledby")).toBeTruthy();
    expect(document.getElementById(panel()!.getAttribute("aria-labelledby")!)?.textContent).toBe("Satış raporu");
  });

  it("sets the frame's limits before its document, and never listens to its messages", async () => {
    const listened: string[] = [];
    const add = EventTarget.prototype.addEventListener;
    vi.spyOn(EventTarget.prototype, "addEventListener").mockImplementation(function (this: EventTarget, ...args) {
      listened.push(args[0]);
      return add.apply(this, args);
    });
    const order: string[] = [];
    const set = Element.prototype.setAttribute;
    vi.spyOn(Element.prototype, "setAttribute").mockImplementation(function (this: Element, name, value) {
      if (this.tagName === "IFRAME") order.push(name.toLowerCase());
      return set.call(this, name, value);
    });
    render(pageTurn().items);
    listened.length = 0;
    await show();
    expect(frame()).not.toBeNull();
    expect(listened).not.toContain("message");
    expect(order).toContain("srcdoc");
    for (const name of ["sandbox", "allow", "referrerpolicy"]) expect(order.indexOf(name), name).toBeLessThan(order.indexOf("srcdoc"));
    expect(order.indexOf("sandbox")).toBeGreaterThanOrEqual(0);
  });

  it("downloads from its header too", async () => {
    render(pageTurn().items);
    await show();
    await click(panel(), "İndir");
    expect(mocks.invoke.mock.calls.map(([command]) => command as string)).toEqual(["save_download"]);
    expect(panel()!.querySelector('[role="status"]')?.textContent).toBe("İndirildi: Satış raporu.html");
  });

  it("says that a deleted page is gone, also in its row", async () => {
    mocks.fetch.mockResolvedValue(served("", 404));
    render(pageTurn().items);
    await show();
    expect(panel()!.textContent).toContain("Sayfa artık yok");
    expect(frame()).toBeNull();
    expect(buttonIn(panel(), "İndir")).toBeUndefined();
    await click(panel(), "Kapat");
    expect(rows()[0]!.textContent).toContain("Sayfa artık yok");
    expect(rows()[0]!.querySelector("button")).toBeNull();
  });

  it.each([["over 2 MiB", () => Promise.resolve(served(new Uint8Array(2 * 1024 * 1024 + 1))), "Sayfa gösterilemeyecek kadar büyük"],
    ["that fails to load", () => Promise.resolve(served("", 502)), "Sayfa açılamadı"],
    ["that cannot be reached", () => Promise.reject(new Error("ağ yok")), "Sayfa açılamadı"]] as const)("a page %s is not shown", async (_name, answer, text) => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    mocks.fetch.mockImplementation(answer);
    render(pageTurn().items);
    await show();
    expect(panel()!.textContent).toContain(text);
    expect(frame()).toBeNull();
    expect(buttonIn(rows()[0], "Göster")).toBeDefined();
  });

  it("a page of exactly 2 MiB is shown, and an answer that comes after closing changes nothing", async () => {
    mocks.fetch.mockResolvedValueOnce(served(new Uint8Array(2 * 1024 * 1024).fill(97)));
    render(pageTurn().items);
    await show();
    expect(frame()).not.toBeNull();
    await click(panel(), "Kapat");
    let finish!: (value: unknown) => void;
    mocks.fetch.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }));
    await click(rows()[0], "Göster");
    expect(panel()!.textContent).toContain("Sayfa yükleniyor…");
    await click(panel(), "Kapat");
    await act(async () => finish(served("", 404)));
    expect(panel()).toBeNull();
  });
});
