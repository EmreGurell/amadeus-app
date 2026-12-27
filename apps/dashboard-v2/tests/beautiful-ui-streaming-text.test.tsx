/** @vitest-environment jsdom */
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { openUrl } from "@tauri-apps/plugin-opener";
import StreamingText, { type StreamingSource } from "@/components/beautiful-ui/streaming-text";
import { matchLinkSource, sourceUrlKey } from "@/components/app/response-markdown";
import { AssistantTurn } from "@/components/app/message-parts";
import type { TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn(() => Promise.resolve()) }));

let root: Root | undefined;
let container: HTMLDivElement;

const SOURCES: StreamingSource[] = [
  { name: "Go sürüm notları", domain: "www.go.dev", href: "https://www.go.dev/doc/go1.24" },
  { name: "https://pkg.example.org/x", domain: "pkg.example.org", href: "https://pkg.example.org/x" },
];

async function render(node: React.ReactNode) {
  await act(async () => { root!.render(node); });
}

const fetchTool = (id: string, url: string, title?: string): TranscriptItem => ({
  id, kind: "tool", tool: "WebFetch", input: { url }, output: title ? `# ${title}\n\nmetin` : "metin", completed: true,
});
const text = (id: string, value: string): TranscriptItem => ({ id, kind: "text", text: value });
const done: TranscriptItem = { id: "done", kind: "done", inputTokens: 1200, outputTokens: 300 };
const user: TranscriptItem = { id: "u1", kind: "user", text: "Go 1.24'te ne değişti?" };

function turn(items: TranscriptItem[], props: Partial<React.ComponentProps<typeof AssistantTurn>> = {}) {
  return <AssistantTurn turn={{ user, items }} assistant={{ label: "" }} sending={false} latest canRetry={false}
    approvalPending={[]} decideApproval={vi.fn()} {...props} />;
}

const markdownRoot = () => container.querySelector<HTMLElement>(".bui-stream-markdown");
const action = (key: string) => container.querySelector<HTMLButtonElement>(`[data-streaming-action="${key}"]`);
const sourcesToggle = () => container.querySelector<HTMLButtonElement>("[data-streaming-actions] button[aria-expanded]");

describe("Streaming Text", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    vi.mocked(openUrl).mockClear();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("draws only its body without data: no demo text, sources, actions or follow-ups", async () => {
    await render(<StreamingText><p>Gövde</p></StreamingText>);
    expect(container.textContent).toBe("Gövde");
    expect(container.querySelector("button")).toBeNull();
    expect(container.querySelector("img")).toBeNull();
  });

  it("stacks sources as host monograms and opens a listed source through the handler", async () => {
    const onOpenSource = vi.fn();
    await render(<StreamingText sources={SOURCES} onOpenSource={onOpenSource} ready={false} />);
    expect(sourcesToggle()?.textContent).toContain("2 kaynak");
    expect(container.querySelector("img")).toBeNull();
    const avatars = [...sourcesToggle()!.querySelectorAll("[data-source-avatar]")].map((avatar) => avatar.textContent);
    expect(avatars).toEqual(["G", "P"]);

    const list = document.getElementById(sourcesToggle()!.getAttribute("aria-controls")!)!;
    expect(sourcesToggle()!.getAttribute("aria-expanded")).toBe("false");
    expect(list.hasAttribute("inert")).toBe(true);
    await act(async () => { sourcesToggle()!.click(); });
    expect(sourcesToggle()!.getAttribute("aria-expanded")).toBe("true");
    expect(list.hasAttribute("inert")).toBe(false);

    const rows = [...list.querySelectorAll("a")];
    expect(rows.map((row) => row.textContent)).toEqual(["GGo sürüm notlarıwww.go.dev", "Phttps://pkg.example.org/xpkg.example.org"]);
    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    await act(async () => { rows[0]!.dispatchEvent(click); });
    expect(click.defaultPrevented).toBe(true);
    expect(onOpenSource).toHaveBeenCalledWith(SOURCES[0], rows[0]);
  });

  it("shows actions and meta only once ready, and confirms a copy for a moment", async () => {
    vi.useFakeTimers();
    const copy = vi.fn();
    const actions = [{ key: "copy", icon: "copy" as const, label: "Kopyala", doneLabel: "Kopyalandı", onClick: copy }];
    await render(<StreamingText ready={false} actions={actions} meta="Tur tamamlandı" />);
    expect(action("copy")).toBeNull();
    expect(container.textContent).not.toContain("Tur tamamlandı");

    await render(<StreamingText ready actions={actions} meta="Tur tamamlandı" />);
    expect(container.textContent).toContain("Tur tamamlandı");
    await act(async () => { action("copy")!.click(); });
    expect(copy).toHaveBeenCalledTimes(1);
    expect(action("copy")!.getAttribute("aria-label")).toBe("Kopyalandı");
    await act(async () => { vi.advanceTimersByTime(1600); });
    expect(action("copy")!.getAttribute("aria-label")).toBe("Kopyala");
  });

  it("keeps the label when the action fails", async () => {
    const actions = [{ key: "copy", icon: "copy" as const, label: "Kopyala", doneLabel: "Kopyalandı",
      onClick: () => Promise.reject(new Error("pano yok")) }];
    await render(<StreamingText actions={actions} />);
    await act(async () => { action("copy")!.click(); });
    expect(action("copy")!.getAttribute("aria-label")).toBe("Kopyala");
  });

  it("lists follow-ups only with data and a handler, and passes the chosen one", async () => {
    const onFollowUp = vi.fn();
    await render(<StreamingText onFollowUp={onFollowUp} />);
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();
    await render(<StreamingText followUps={["Ya Go 1.23?"]} />);
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();
    await render(<StreamingText followUps={["Ya Go 1.23?", "Örnek göster"]} onFollowUp={onFollowUp} ready={false} />);
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();

    await render(<StreamingText followUps={["Ya Go 1.23?", "Örnek göster"]} onFollowUp={onFollowUp} />);
    const buttons = [...container.querySelectorAll<HTMLButtonElement>("[data-streaming-follow-ups] button")];
    expect(buttons.map((button) => button.textContent)).toEqual(["Ya Go 1.23?", "Örnek göster"]);
    await act(async () => { buttons[1]!.click(); });
    expect(onFollowUp).toHaveBeenCalledWith("Örnek göster", 1);
  });

  it("compares addresses without fragment, trailing slash or host case", () => {
    expect(sourceUrlKey("https://Go.dev/doc/#top")).toBe(sourceUrlKey("https://go.dev/doc"));
    expect(sourceUrlKey("https://go.dev/doc?a=1")).not.toBe(sourceUrlKey("https://go.dev/doc"));
    expect(sourceUrlKey("javascript:alert(1)")).toBeNull();
    expect(sourceUrlKey("bozuk")).toBeNull();
  });
});

describe("the assistant reply on Streaming Text", () => {
  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    vi.mocked(openUrl).mockClear();
  });
  afterEach(async () => {
    await act(async () => { root?.unmount(); });
    root = undefined;
    document.body.innerHTML = "";
    vi.unstubAllGlobals();
  });

  it("keeps the Markdown and turns links to the turn's sources into their own chips", async () => {
    await render(turn([
      fetchTool("f1", "https://go.dev/doc/go1.24", "Go 1.24 Release Notes"),
      fetchTool("f2", "https://pkg.go.dev/iter", "iter package"),
      text("t1", "## Özet\n\nBkz. [notlar](https://go.dev/doc/go1.24/) ve [iter](https://pkg.go.dev/iter); "
        + "ayrıca [blog](https://blog.example.com/x).\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n`kod`"),
      done,
    ]));
    expect(container.querySelector("h2")?.textContent).toBe("Özet");
    expect(container.querySelector("table")).not.toBeNull();
    expect(container.querySelector("code")?.textContent).toBe("kod");

    const chips = [...container.querySelectorAll<HTMLAnchorElement>("[data-source-chip]")];
    expect(chips.map((chip) => chip.textContent)).toEqual(["Ggo.dev", "Ppkg.go.dev"]);
    // Each chip carries the link's own address, not the matched source's (the first one ends in "/").
    expect(chips.map((chip) => chip.getAttribute("href"))).toEqual(["https://go.dev/doc/go1.24/", "https://pkg.go.dev/iter"]);
    // A reloaded answer does not pop its chips in.
    expect(chips.every((chip) => !chip.getAttribute("style"))).toBe(true);
    // The unmatched link stays the normal Markdown link.
    const links = [...container.querySelectorAll('[data-streamdown="link"]')];
    expect(links.map((link) => link.textContent)).toEqual(["blog"]);

    const click = new MouseEvent("click", { bubbles: true, cancelable: true });
    await act(async () => { chips[1]!.dispatchEvent(click); });
    expect(click.defaultPrevented).toBe(true);
    expect(openUrl).toHaveBeenCalledWith("https://pkg.go.dev/iter");

    expect(sourcesToggle()?.textContent).toContain("2 kaynak");
    expect(container.textContent).toContain("Tur tamamlandı · 2 araç · 1,5K token");
  });

  it("opens the link's own address when it only matches a source after normalising", async () => {
    await render(turn([
      fetchTool("f1", "https://go.dev/doc", "Belgeler"),
      text("t1", "[belgeler](https://go.dev/doc/#kurulum)"),
      done,
    ]));
    const chip = container.querySelector<HTMLAnchorElement>("[data-source-chip]")!;
    expect(chip.textContent).toBe("Ggo.dev");
    expect(chip.getAttribute("href")).toBe("https://go.dev/doc/#kurulum");
    expect(chip.getAttribute("title")).toBe("Belgeler · https://go.dev/doc/#kurulum");
    await act(async () => { chip.click(); });
    expect(openUrl).toHaveBeenCalledWith("https://go.dev/doc/#kurulum");
    expect(openUrl).not.toHaveBeenCalledWith("https://go.dev/doc");
  });

  it("prefers the exactly matching source when several share a link's key", async () => {
    const sources: StreamingSource[] = [
      { name: "Eğik çizgisiz", domain: "a.example.com", href: "https://a.example.com/yol" },
      { name: "Eğik çizgili", domain: "a.example.com", href: "https://a.example.com/yol/" },
    ];
    const byKey = new Map([[sourceUrlKey(sources[0]!.href)!, sources]]);
    expect(matchLinkSource("https://a.example.com/yol/", byKey)).toBe(sources[1]);
    expect(matchLinkSource("https://a.example.com/yol", byKey)).toBe(sources[0]);
    expect(matchLinkSource("https://A.example.com/yol#x", byKey)).toBe(sources[0]);
    expect(matchLinkSource("https://b.example.com/yol", byKey)).toBeUndefined();

    await render(turn([
      fetchTool("f1", "https://go.dev/doc", "Eğik çizgisiz"),
      fetchTool("f2", "https://go.dev/doc/", "Eğik çizgili"),
      text("t1", "[iki](https://go.dev/doc/) ve [bir](https://go.dev/doc)"),
      done,
    ]));
    const chips = [...container.querySelectorAll<HTMLAnchorElement>("[data-source-chip]")];
    expect(chips.map((chip) => chip.getAttribute("title"))).toEqual([
      "Eğik çizgili · https://go.dev/doc/", "Eğik çizgisiz · https://go.dev/doc"]);
  });

  it("leaves a link alone when its source only arrives in a failed tool call", async () => {
    await render(turn([
      { ...fetchTool("f1", "https://go.dev/doc/go1.24"), isError: true },
      text("t1", "[notlar](https://go.dev/doc/go1.24)"),
      done,
    ]));
    expect(container.querySelector("[data-source-chip]")).toBeNull();
    expect(sourcesToggle()).toBeNull();
  });

  it("turns a link into a chip when its source arrives after the text", async () => {
    const before = [text("t1", "[notlar](https://go.dev/doc/go1.24)")];
    await render(turn(before, { sending: true }));
    expect(container.querySelector("[data-source-chip]")).toBeNull();
    await render(turn([...before, fetchTool("f1", "https://go.dev/doc/go1.24", "Notlar")], { sending: true }));
    expect(container.querySelector("[data-source-chip]")?.textContent).toBe("Ggo.dev");
  });

  it("copies the reply text with feedback and retries by the same rule as before", async () => {
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    const onRetry = vi.fn();
    await render(turn([text("t1", "Birinci"), text("t2", "İkinci"), done], { canRetry: true, onRetry }));
    await act(async () => { action("copy")!.click(); });
    expect(writeText).toHaveBeenCalledWith("Birinci\n\nİkinci");
    expect(action("copy")!.getAttribute("aria-label")).toBe("Kopyalandı");
    await act(async () => { action("retry")!.click(); });
    expect(onRetry).toHaveBeenCalledWith("Go 1.24'te ne değişti?", []);
    expect(container.querySelector('[aria-label*="Beğen"], [aria-label="Action"]')).toBeNull();

    await render(turn([text("t1", "Birinci"), done], { canRetry: true, onRetry, latest: false }));
    expect(action("retry")).toBeNull();
    expect(action("copy")).not.toBeNull();
  });

  it("does not confirm a copy the clipboard refused", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => undefined);
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText: () => Promise.reject(new Error("izin yok")) } });
    await render(turn([text("t1", "Yanıt"), done]));
    await act(async () => { action("copy")!.click(); });
    expect(action("copy")!.getAttribute("aria-label")).toBe("Kopyala");
  });

  it("reveals the streaming words with a caret, and drops both when the stream ends", async () => {
    await render(turn([text("t1", "Birinci paragraf."), { id: "tool", kind: "tool", tool: "bash", input: { command: "ls" } },
      text("t2", "Akan yanıt metni")], { sending: true }));
    const roots = [...container.querySelectorAll<HTMLElement>(".bui-stream-markdown")];
    expect(roots).toHaveLength(2);
    // Only the text at the stream's end carries the caret and the word reveal.
    expect(roots[0]!.getAttribute("style") ?? "").not.toContain("--streamdown-caret");
    expect(roots[0]!.querySelector("[data-sd-animate]")).toBeNull();
    expect(roots[1]!.getAttribute("style")).toContain("--streamdown-caret");
    expect(roots[1]!.querySelector("[data-sd-animate]")?.getAttribute("style")).toContain("--sd-animation: sd-blurIn");
    expect(action("copy")).toBeNull();

    await render(turn([text("t1", "Birinci paragraf."), { id: "tool", kind: "tool", tool: "bash", input: { command: "ls" }, completed: true },
      text("t2", "Akan yanıt metni"), done]));
    expect(container.querySelector("[data-sd-animate]")).toBeNull();
    expect(container.querySelector('.bui-stream-markdown[style*="--streamdown-caret"]')).toBeNull();
    expect(container.textContent).toContain("Akan yanıt metni");
    expect(action("copy")).not.toBeNull();
  });

  it("plays nothing for a reloaded reply", async () => {
    await render(turn([text("t1", "Geçmiş yanıt"), done]));
    expect(container.querySelector("[data-sd-animate]")).toBeNull();
    expect(markdownRoot()!.getAttribute("style") ?? "").not.toContain("--streamdown-caret");
  });

  it("keeps the caret but not the word reveal under reduced motion", async () => {
    vi.stubGlobal("matchMedia", (query: string) => ({ matches: query.includes("reduce"), media: query,
      addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {} }));
    await render(turn([text("t1", "Akan yanıt")], { sending: true }));
    expect(container.querySelector("[data-sd-animate]")).toBeNull();
    expect(markdownRoot()!.getAttribute("style")).toContain("--streamdown-caret");
  });

  it("lists follow-ups under the finished latest turn and sends the chosen one", async () => {
    const onFollowUp = vi.fn();
    await render(turn([text("t1", "Yanıt"), done], { onFollowUp }));
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();

    await render(turn([text("t1", "Yanıt"), done], { onFollowUp, followUps: ["Örnek göster"] }));
    await act(async () => { container.querySelector<HTMLButtonElement>("[data-streaming-follow-ups] button")!.click(); });
    expect(onFollowUp).toHaveBeenCalledWith("Örnek göster");

    await render(turn([text("t1", "Yanıt"), done], { onFollowUp, followUps: ["Örnek göster"], latest: false }));
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();
    await render(turn([text("t1", "Yanıt")], { onFollowUp, followUps: ["Örnek göster"], sending: true }));
    expect(container.querySelector("[data-streaming-follow-ups]")).toBeNull();
  });
});
