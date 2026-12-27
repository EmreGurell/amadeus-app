// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { BrowserCard, BrowserLarge, browserParts, useBrowserPlace } from "@/components/app/browser-strip";
import { WorkspaceColumns } from "@/components/app/workspace-columns";
import { useChatBrowser } from "@/hooks/use-chat-browser";
import type { ChatSubagent } from "@/hooks/use-subagents";
import { resetBrowserEndpointMemory } from "@/lib/chat-browser";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(async () => null), Channel: class {} }));
vi.mock("@xterm/xterm", () => ({ Terminal: class {} }));
vi.mock("@xterm/addon-fit", () => ({ FitAddon: class {} }));
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });

let root: Root;
let container: HTMLDivElement;
let pages: Record<string, Record<string, unknown>>;
const page = (id: string, title: string) => ({ session_id: id, open: true, control: false, turn: "", busy: false, url: `https://${title}.com/`, title, width: 1280, height: 800, dialog: null });
const helper = (agent: string, browser: boolean) => ({ agent_id: agent, session_id: `rm-1.${agent}`, task: "", state: "working", awaiting_approval: false, browser, queued: [], last_message: "", joined_at: "" }) as unknown as ChatSubagent;
const flush = async () => { await act(async () => { for (let i = 0; i < 8; i++) await Promise.resolve(); }); };
const pass = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
const button = (name: string) => [...document.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name)!;
const press = async (name: string) => { await act(async () => button(name).click()); await flush(); };
const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST").map((call) => call[3] as Record<string, unknown>).filter((body) => body.action !== "size");
const views = () => [...document.querySelectorAll<HTMLInputElement>("[data-browser-view] input[aria-label='Adres']")].map((input) => input.value);

function Chat({ subagents, calls }: { subagents: ChatSubagent[]; calls: number }) {
  const [cards, setCards] = useState<HTMLElement | null>(null);
  const browser = useChatBrowser({ sessionId: 7, gatewaySessionId: "chat-7", calls });
  const place = useBrowserPlace(browser, "7", true, browserParts(subagents));
  return <><BrowserCard browser={browser} place={place} /><div ref={setCards} data-cards="" />
    <BrowserLarge browser={browser} place={place} subagents={subagents} sessionId={7} cards={cards} assistantName="Hera" /></>;
}
function Window(props: Parameters<typeof Chat>[0]) {
  const [open, setOpen] = useState(false);
  return <WorkspaceColumns cwd="/is" open={open} onOpenChange={setOpen}><Chat {...props} /></WorkspaceColumns>;
}
const render = async (props: Parameters<typeof Chat>[0], inWindow = true) => { await act(async () => root.render(inWindow ? <Window {...props} /> : <Chat {...props} />)); await flush(); };

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  resetBrowserEndpointMemory();
  pages = { "chat-7": page("chat-7", "ana"), "rm-1.medea": page("rm-1.medea", "medea"), "rm-1.kirke": page("rm-1.kirke", "kirke") };
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, path: string, body?: Record<string, unknown>) => {
    const id = method === "POST" ? String(body?.session_id) : new URLSearchParams(path.split("?")[1]).get("session_id")!;
    if (body?.action === "take") pages[id] = { ...pages[id], control: true, turn: `t-${id}` };
    return pages[id];
  });
  container = document.createElement("div"); document.body.append(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); container.remove(); vi.useRealTimers(); });

it("gives a sub-agent with a page its own picture, and brings the one that is enlarged to the front", async () => {
  await render({ calls: 1, subagents: [helper("medea", true), helper("kirke", false)] });
  expect(document.querySelectorAll("[data-cards] [data-browser-card]")).toHaveLength(1);
  expect(mocks.apiJson.mock.calls.some((call) => String(call[2]).includes("kirke"))).toBe(false); // no page: not asked for
  await press("medea tarayıcısını büyüt");
  expect(views()).toEqual(["https://medea.com/"]);
  await press("Hera");
  expect(views()).toEqual(["https://ana.com/"]);
});

it("shows all pages at once, and what the person does goes to the one it was done in", async () => {
  await render({ calls: 1, subagents: [helper("medea", true), helper("kirke", true)] });
  await press("Tarayıcıyı büyüt");
  await press("Hepsini göster");
  expect(views()).toEqual(["https://ana.com/", "https://medea.com/", "https://kirke.com/"]);
  const pane = document.querySelector("section[aria-label='kirke']")!;
  expect(pane.firstElementChild!.textContent).toBe("kirke"); // whose it is stands above it
  await act(async () => [...pane.querySelectorAll("button")].find((b) => b.textContent === "Kontrolü al")!.click());
  await flush();
  expect(posts()).toEqual([{ session_id: "rm-1.kirke", action: "take" }]);
  expect(pane.textContent).toContain("yardımcı bota yaz");
  await press("medea");
  expect(views()).toEqual(["https://medea.com/"]);
});

it("works when only a sub-agent uses the browser, and lets go of a page that is gone", async () => {
  await render({ calls: 0, subagents: [helper("medea", true)] });
  expect(document.querySelectorAll("[data-browser-card]")).toHaveLength(1);
  await press("medea tarayıcısını büyüt");
  expect(views()).toEqual(["https://medea.com/"]);
  expect(button("Hepsini göster")).toBeUndefined(); // one page: nothing to choose
  await render({ calls: 0, subagents: [helper("medea", false)] });
  await pass(500);
  expect(views()).toEqual([]);
  expect(document.querySelectorAll("[data-browser-card]")).toHaveLength(0);
});

it("does the same in a window without the panel", async () => {
  await render({ calls: 1, subagents: [helper("medea", true)] }, false);
  await press("medea tarayıcısını büyüt");
  expect(document.querySelector("[role=dialog]")).toBeTruthy();
  expect(views()).toEqual(["https://medea.com/"]);
  await press("Hepsini göster");
  expect(views()).toEqual(["https://ana.com/", "https://medea.com/"]);
});
