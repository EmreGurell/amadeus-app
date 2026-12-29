// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { BrowserCard, BrowserLarge, useBrowserPlace } from "@/components/app/browser-strip";
import { WorkspaceColumns } from "@/components/app/workspace-columns";
import { useChatBrowser } from "@/hooks/use-chat-browser";
import { BrowserPictures, browserTurn, browserCalls, browserSiteLine, parseChatBrowser, queueInput, resetBrowserEndpointMemory, typedAddress, type BrowserInput } from "@/lib/chat-browser";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => {}), Channel: class {} }));
vi.mock("@xterm/xterm", () => ({ Terminal: class {} }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class {} }));
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });

let root: Root;
let container: HTMLDivElement;
let page: Record<string, unknown>;
const closed = { session_id: "chat-7", open: false, control: false, busy: false, url: "", title: "", width: 1280, height: 800, dialog: null };
const gets = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "GET");
const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST").map((call) => call[3] as Record<string, unknown>);
const inputs = () => posts().filter((body) => body.action === "input").flatMap((body) => body.inputs as BrowserInput[]);
const flush = async () => { await act(async () => { for (let i = 0; i < 6; i++) await Promise.resolve(); }); };
const pass = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };

function Harness({ sessionId = 7, calls = 1, turnActive = false, shown = true }: { sessionId?: number; calls?: number; turnActive?: boolean; shown?: boolean }) {
  const browser = useChatBrowser({ sessionId, gatewaySessionId: `chat-${sessionId}`, calls, turnActive, shown });
  const place = useBrowserPlace(browser, `${sessionId}`, shown);
  return <><BrowserCard browser={browser} place={place} /><BrowserLarge browser={browser} place={place} /></>;
}
// With the right web panel, as in the main window.
function Window({ start = false, ...props }: Parameters<typeof Harness>[0] & { start?: boolean }) {
  const [open, setOpen] = useState(start);
  return <WorkspaceColumns cwd="/is" open={open} onOpenChange={setOpen} titleBarControls={<button onClick={() => setOpen(!open)}>Panel</button>}>
    <Harness {...props} /></WorkspaceColumns>;
}
const render = async (props: Parameters<typeof Harness>[0] = {}) => { await act(async () => root.render(<Harness {...props} />)); await flush(); };
const button = (name: string) => [...document.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name || b.textContent === name)!;
const press = async (name: string) => { await act(async () => button(name).click()); await flush(); };
const strip = () => container.querySelector("[data-browser-strip]");
const keys = () => document.querySelector<HTMLTextAreaElement>("textarea[aria-label='Sayfaya yaz']")!;

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  resetBrowserEndpointMemory();
  page = { ...closed, open: true, url: "https://ornek.com/a?b=c", title: "Mağaza" };
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string, body?: Record<string, unknown>) => {
    if (method === "POST") {
      if (body?.action === "take") page = { ...page, control: true, turn: "t1" };
      if (body?.action === "release") page = { ...page, control: false, turn: "" };
      if (body?.action === "close") page = closed;
      if (body?.action === "remember") page = { ...page, saved: true, signed_in: true };
      return page;
    }
    return path.includes("frame=1") && page.open ? { image: "anBn", ...page } : page;
  });
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.useRealTimers(); });

it("never asks in a chat whose bot used no browser, nor in one that is not on screen", async () => {
  await render({ calls: 0 });
  await render({ calls: 1, shown: false });
  await pass(60_000);
  expect(mocks.apiJson).not.toHaveBeenCalled();
  expect(strip()).toBeNull();
});

it("asks once when no page is open, and again when the bot uses the browser", async () => {
  page = closed;
  await render();
  await pass(60_000);
  expect(gets()).toHaveLength(1);
  page = { ...closed, open: true, url: "https://ornek.com/", title: "" };
  await render({ calls: 2 });
  expect(strip()?.textContent).toContain("ornek.com");
});

it("shows the page as a picture card, slowly renewed, and fetches none once it is put away", async () => {
  await render();
  expect(container.querySelector("[data-browser-card] img")?.getAttribute("src")).toBe("data:image/jpeg;base64,anBn");
  await pass(17_000);
  expect(gets()).toHaveLength(3);
  await press("Görüntüyü gizle");
  expect(container.querySelector("img")).toBeNull();
  const before = gets().length;
  await pass(31_000);
  expect(gets().slice(before).length).toBe(2);
  expect(gets().slice(before).every((call) => !String(call[2]).includes("frame"))).toBe(true);
  await press("Botun tarayıcısını göster");
  expect(container.querySelector("[data-browser-card] img")).not.toBeNull();
});

it("keeps giving back in sight while the person has the page", async () => {
  page = { ...page, control: true, turn: "t1" };
  await render();
  expect(strip()?.textContent).toContain("Tarayıcı sende: ornek.com");
  await press("Bota geri ver");
  expect(posts()).toEqual([{ session_id: "chat-7", action: "release" }]);
});

it("remembers a gateway without the route", async () => {
  mocks.apiJson.mockRejectedValue(Object.assign(new Error("404"), { status: 404, body: "404 page not found\n" }));
  await render();
  await render({ calls: 2 });
  await pass(60_000);
  expect(gets()).toHaveLength(1);
  expect(strip()).toBeNull();
});

it("sends clicks and keys only after the take-over, in order, and gives the page back", async () => {
  await render();
  await press("Tarayıcıyı büyüt");
  const picture = document.querySelector<HTMLElement>("[data-browser-picture]")!;
  picture.getBoundingClientRect = () => ({ left: 100, top: 50, width: 640, height: 400, right: 740, bottom: 450, x: 100, y: 50, toJSON: () => "" });
  const click = async (x: number, y: number) => { await act(async () => { picture.dispatchEvent(new MouseEvent("click", { bubbles: true, clientX: x, clientY: y, detail: 1 })); }); await flush(); };
  await click(420, 250);
  expect(posts()).toEqual([]);
  expect(keys()).toBeNull();
  await press("Kontrolü al");
  expect(posts()).toEqual([{ session_id: "chat-7", action: "take" }]);
  expect(document.activeElement).toBe(keys());
  await click(420, 250);
  await act(async () => {
    keys().value = "gizli";
    keys().dispatchEvent(new InputEvent("input", { bubbles: true }));
    for (const key of ["Tab", "Escape", "F5"]) keys().dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key }));
  });
  await flush();
  expect(inputs()).toEqual([{ type: "click", x: 640, y: 400, clicks: 1 }, { type: "text", text: "gizli" }, { type: "key", key: "Tab" }, { type: "key", key: "Escape" }]);
  expect(keys().value).toBe("");
  expect(document.body.innerHTML).not.toContain("gizli");
  expect(document.querySelector("[data-browser-view]")).not.toBeNull(); // Escape is the page's
  await press("Bota geri ver");
  expect(posts().at(-1)).toEqual({ session_id: "chat-7", action: "release" });
  expect(button("Kontrolü al")).toBeTruthy();
});

it("shows the page's question as plain text and sends the answer", async () => {
  page = { ...page, control: true, turn: "t1", dialog: { id: 4, kind: "confirm", message: "<b>Silinsin mi?</b>" } };
  await render();
  await press("Tarayıcıyı büyüt");
  const box = document.querySelector("[role=alertdialog]")!;
  expect(box.textContent).toContain("<b>Silinsin mi?</b>");
  expect(document.activeElement?.textContent).toBe("İptal");
  await press("İptal");
  expect(inputs()).toEqual([{ type: "dialog", box: 4, accept: false }]);
});

it("drops what was waiting when a step fails, and says why", async () => {
  page = { ...page, control: true, turn: "t1" };
  await render();
  await press("Tarayıcıyı büyüt");
  mocks.apiJson.mockImplementation(async (_s: string, method: string) => {
    if (method === "POST") throw Object.assign(new Error("x"), { status: 409, body: JSON.stringify({ error: "Tarayıcının kontrolü sende değil" }) });
    return page;
  });
  await act(async () => { button("Önceki sayfa").click(); button("Sayfayı yenile").click(); });
  await flush();
  expect(inputs()).toEqual([{ type: "back" }]);
  expect(document.querySelector("[role=alert]")?.textContent).toBe("Tarayıcının kontrolü sende değil");
});

const panel = () => document.querySelector<HTMLElement>("[aria-label='Terminal paneli']")!;
const inWindow = async (props: Parameters<typeof Window>[0] = {}) => { await act(async () => root.render(<Window {...props} />)); await flush(); };

it("enlarges into the right web panel, not a dialog, and brings the card back when the tab is closed", async () => {
  await inWindow();
  expect(panel().hidden).toBe(true);
  await press("Tarayıcıyı büyüt");
  expect(document.querySelector("[role=dialog]")).toBeNull();
  expect(panel().hidden).toBe(false);
  expect(panel().querySelector("[data-browser-view] img")?.getAttribute("src")).toBe("data:image/jpeg;base64,anBn");
  expect(document.querySelector("[role=tab][aria-selected=true]")?.textContent).toBe("Botun tarayıcısı");
  await press("Kontrolü al");
  expect(document.activeElement).toBe(keys());
  await act(async () => { keys().value = "a"; keys().dispatchEvent(new InputEvent("input", { bubbles: true })); });
  await flush();
  expect(inputs()).toEqual([{ type: "text", text: "a" }]);
  await press("Botun tarayıcısı sekmesini kapat");
  expect(panel().hidden).toBe(true); // it was opened for the page only
  expect(document.querySelector("[data-browser-card]")?.textContent).toContain("Bota geri ver");
  await press("Tarayıcıyı büyüt");
  expect(panel().querySelector("[data-browser-view]")).not.toBeNull();
});

it("gives the page the panel's shape while it is there, and its own size after", async () => {
  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
  const height = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(700);
  await inWindow();
  await press("Tarayıcıyı büyüt");
  await pass(300);
  const sizes = () => posts().filter((body) => body.action === "size").map((body) => [body.session_id, body.height]);
  expect(sizes()).toEqual([["chat-7", 1400]]);
  await press("Botun tarayıcısı sekmesini kapat");
  expect(sizes()).toEqual([["chat-7", 1400], ["chat-7", 0]]);
  width.mockRestore(); height.mockRestore();
});

it("shows the card again while the panel is hidden, and comes back to the front", async () => {
  await inWindow();
  await press("Tarayıcıyı büyüt");
  await press("Panel");
  expect(document.querySelector("[data-browser-card]")).not.toBeNull();
  expect(document.querySelector("[data-browser-view]")).toBeNull();
  await press("Tarayıcıyı büyüt");
  expect(panel().hidden).toBe(false);
  expect(document.querySelector("[data-browser-view]")).not.toBeNull();
});

it("takes its tab away when the page is closed or the chat leaves, and leaves the person's own panel open", async () => {
  await inWindow({ start: true });
  await press("Tarayıcıyı büyüt");
  page = closed;
  await pass(1000);
  expect(document.querySelector("#bot-browser-tab")).toBeNull();
  expect(panel().hidden).toBe(false);
  page = { ...closed, open: true, url: "https://ornek.com/" };
  await inWindow({ start: true, calls: 2 });
  await press("Tarayıcıyı büyüt");
  expect(document.querySelector("#bot-browser-tab")).not.toBeNull();
  await inWindow({ start: true, calls: 2, shown: false });
  expect(document.querySelector("#bot-browser-tab")).toBeNull();
});

it("sends what was typed before giving back, each with its turn", async () => {
  page = { ...page, control: true, turn: "t1" };
  await render();
  await press("Tarayıcıyı büyüt");
  let go: () => void = () => {};
  const answer = mocks.apiJson.getMockImplementation()!;
  mocks.apiJson.mockImplementation(async (...args: unknown[]) => {
    if ((args[3] as { action?: string } | undefined)?.action === "input" && posts().length === 1) await new Promise<void>((done) => { go = done; });
    return answer(...args);
  });
  const type = (text: string) => { keys().value = text; keys().dispatchEvent(new InputEvent("input", { bubbles: true })); };
  await act(async () => { type("a"); type("b"); });
  await press("Bota geri ver");
  expect(posts().map((body) => body.action)).toEqual(["input"]);
  await act(async () => { go(); });
  await flush();
  expect(posts().map((body) => [body.action, body.turn])).toEqual([["input", "t1"], ["input", "t1"], ["release", undefined]]);
  expect(inputs()).toEqual([{ type: "text", text: "a" }, { type: "text", text: "b" }]);
});

it("does not go back to a picture asked for before a click", async () => {
  page = { ...page, control: true, turn: "t1" };
  await render();
  await press("Tarayıcıyı büyüt");
  const answer = mocks.apiJson.getMockImplementation()!;
  let late: (value: unknown) => void = () => {};
  mocks.apiJson.mockImplementationOnce(() => new Promise((done) => { late = done; }));
  await pass(400);
  mocks.apiJson.mockImplementation(answer as never);
  await act(async () => { button("Sayfayı yenile").click(); });
  await flush();
  await act(async () => { late({ ...page, title: "Eski", image: "ZXNraQ==" }); });
  await flush();
  expect(document.body.innerHTML).not.toContain("Eski");
  expect(document.body.innerHTML).not.toContain("ZXNraQ==");
});

it("goes away when the page is closed or another chat is shown", async () => {
  await render();
  await press("Botun tarayıcısını kapat");
  expect(strip()).toBeNull();
  page = { ...closed, open: true, url: "https://ornek.com/" };
  await render({ calls: 2 });
  expect(strip()).not.toBeNull();
  await render({ sessionId: 8, calls: 0 });
  expect(strip()).toBeNull();
});

it("knows the bot's own browser calls", () => {
  const tool = (name: string): TranscriptItem => ({ id: name, kind: "tool", tool: name });
  expect(browserCalls([tool("Browser"), tool("mcp__amadeus__BrowserAct"), tool("mcp__other__Browser"), tool("Read"), { id: "t", kind: "text", text: "Browser" }])).toBe(2);
  expect(browserTurn([{ items: [tool("Browser")] }, { items: [tool("Browser"), tool("Read")] }, { items: [tool("Read")] }])).toBe(1);
  expect(browserTurn([{ items: [] }])).toBe(-1);
  expect(browserSiteLine({ url: "https://a.com/yol?gizli=1", title: "A\nB" })).toBe("a.com · A B");
  expect(browserSiteLine({ url: "", title: "" })).toBe("boş sayfa");
});

it("joins letters and wheel steps, and reads an address", () => {
  let q: BrowserInput[] = [];
  for (const next of [{ type: "text", text: "a" }, { type: "text", text: "ş" }, { type: "key", key: "Tab" }, { type: "scroll", x: 1, y: 1, dy: 50 }, { type: "scroll", x: 2, y: 2, dy: -20 }] as BrowserInput[]) q = queueInput(q, next);
  expect(q).toEqual([{ type: "text", text: "aş" }, { type: "key", key: "Tab" }, { type: "scroll", x: 2, y: 2, dy: 30 }]);
  expect(queueInput([], { type: "text", text: "😀".repeat(2500) })).toHaveLength(2);
  expect(typedAddress("ornek.com/a")).toBe("https://ornek.com/a");
  expect(typedAddress("iki kelime")).toBeNull();
});

it("asks for the size again when a long step outlasted the wait, only while it is still wanted", async () => {
  const width = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(640);
  const height = vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockReturnValue(700);
  const answer = mocks.apiJson.getMockImplementation()!;
  const waiting: ((error: unknown) => void)[] = [];
  mocks.apiJson.mockImplementation((...call: unknown[]) => (call[3] as { action?: string } | undefined)?.action === "size"
    ? new Promise((_, reject) => waiting.push(reject)) : answer(...call));
  const sizes = () => posts().filter((body) => body.action === "size").map((body) => body.height);
  const late = async () => { waiting.shift()!(Object.assign(new Error("geç"), { status: 504 })); await flush(); };
  await inWindow();
  await press("Tarayıcıyı büyüt");
  await pass(300);
  expect(sizes()).toEqual([1400]);
  await late();
  expect(sizes()).toEqual([1400, 1400]);
  await press("Botun tarayıcısı sekmesini kapat");
  await late(); // nobody wants that one any more
  expect(sizes()).toEqual([1400, 1400, 0]);
  waiting.shift()!(Object.assign(new Error("yok"), { status: 404 }));
  await flush();
  expect(sizes()).toEqual([1400, 1400, 0]);
  width.mockRestore(); height.mockRestore();
});

it("remembers the login of the site at the person's button, after what they typed", async () => {
  await render();
  await press("Tarayıcıyı büyüt");
  expect(button("Girişimi hatırla")).toBeUndefined(); // an older gateway tells no site
  page = { ...page, site: "ornek.com", saved: false, signed_in: false };
  await pass(1000);
  expect(button("Girişimi hatırla")).toBeUndefined(); // the bot has the page
  await press("Kontrolü al");
  await act(async () => { keys().value = "a"; keys().dispatchEvent(new InputEvent("input", { bubbles: true })); });
  await press("Girişimi hatırla");
  expect(posts().map((body) => body.action)).toEqual(["take", "input", "remember"]);
  expect(button("Girişimi hatırla")).toBeUndefined();
  expect(document.querySelector("[data-browser-view]")?.textContent).toContain("Giriş hatırlanıyor");
  page = { ...page, signed_in: false }; // saved, but this page is a stranger's
  await pass(1000);
  expect(button("Girişimi hatırla")).toBeTruthy();
});

it("shows a window the page opened, and what is typed next is for it alone", async () => {
  page = { ...page, control: true, turn: "t1", site: "ornek.com" };
  await render();
  await press("Tarayıcıyı büyüt");
  expect(button("Pencereyi kapat")).toBeUndefined();
  const picture = () => document.querySelector("[data-browser-view] img");
  page = { ...page, image: undefined };
  await pass(400);
  expect(picture()).toBeTruthy(); // one that could not be taken: the last one stays
  page = { ...page, turn: "t1.1", window: true, site: "", url: "https://kimlik.com/gir", title: "Giriş" };
  await pass(400);
  expect(picture()).toBeNull(); // but never the page's for the window
  expect(document.querySelector("[data-browser-view]")?.textContent).toContain("Site ayrı bir pencere açtı.");
  expect(button("Girişimi hatırla")).toBeUndefined();
  await act(async () => { keys().value = "a"; keys().dispatchEvent(new InputEvent("input", { bubbles: true })); });
  await flush();
  await press("Pencereyi kapat");
  expect(posts().map((body) => [body.action, body.turn])).toEqual([["input", "t1.1"], ["input", "t1.1"]]);
  expect(inputs()).toEqual([{ type: "text", text: "a" }, { type: "close" }]);
});

it("asks for the next picture at once while the gateway holds the question until there is one, and draws it apart from the chat", async () => {
  let draws = 0;
  function Counted() { draws++; return <Harness turnActive />; }
  let frame = 1;
  mocks.apiJson.mockImplementation(async (_s: string, method: string, path: string, body?: Record<string, unknown>) => {
    if (method === "POST") { if (body?.action === "take") page = { ...page, control: true, turn: "t1" }; return page; }
    const known = new URLSearchParams(path.split("?")[1]).get("after");
    return { ...page, mark: `${frame}.a`, ...(known === `${frame}.a` ? {} : { image: btoa(`kare ${frame}`) }) };
  });
  await act(async () => root.render(<Counted />)); await flush();
  await press("Tarayıcıyı büyüt");
  await pass(100);
  const shown = () => document.querySelector("[data-browser-view] img")?.getAttribute("src");
  expect(shown()).toBe(`data:image/jpeg;base64,${btoa("kare 1")}`);
  const before = gets().length;
  const view = document.querySelector("[data-browser-view]");
  for (frame = 2; frame < 22; frame++) {
    await pass(25);
    expect(shown()).toBe(`data:image/jpeg;base64,${btoa(`kare ${frame}`)}`);
  }
  expect(gets().length - before).toBe(20);
  expect(String(gets().at(-1)![2])).toContain("&after=20.a");
  expect(draws).toBe(1);
  expect(document.querySelector("[data-browser-view]")).toBe(view);
  frame = 21;
  await pass(100);
  expect(shown()).toBe(`data:image/jpeg;base64,${btoa("kare 21")}`); // unchanged: none is sent, the last stays
});

it("keeps a picture only while it shows what is in front, and forgets its mark with it", () => {
  const seen: (string | null)[] = [];
  const pictures = new BrowserPictures();
  pictures.subscribe(() => seen.push(pictures.image));
  const at = (more: Record<string, unknown>) => parseChatBrowser({ ...closed, open: true, ...more });
  pictures.take(at({ image: "YQ==", mark: "1.a" }));
  pictures.take(at({ mark: "1.b", turn: "t1" }));
  expect([pictures.image, pictures.mark]).toEqual(["YQ==", "1.b"]);
  pictures.take(at({ turn: "t1" })); // the answer to a click names nothing
  expect(pictures.mark).toBe("1.b");
  pictures.take(at({ mark: "2.c", turn: "t1.1", window: true }));
  expect([pictures.image, pictures.mark]).toEqual([null, ""]);
  pictures.take(at({ image: "Yg==", mark: "3.d", turn: "t1.1", window: true }));
  pictures.take(parseChatBrowser(closed));
  expect(seen).toEqual(["YQ==", null, "Yg==", null]);
});
