// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { TranscriptItem } from "@amadeus/chat-core/transcript";
import { ComputerCard, SubagentComputers } from "@/components/app/computer-card";
import type { ChatSubagent } from "@/hooks/use-subagents";
import { useChatComputer } from "@/hooks/use-chat-computer";
import { computerCalls, computerStepText, computerTurn, parseChatComputer, resetComputerEndpointMemory } from "@/lib/chat-computer";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let live: Record<string, unknown>;
let refuse: unknown;
const closed = { session_id: "chat-7", open: false, control: false, busy: false, waiting: false, app: "", window: "", doing: "", done: false, name: "" };
const call = (tool: string, id = tool) => ({ id, kind: "tool", tool, input: {} }) as unknown as TranscriptItem;
const used = [call("mcp__amadeus__Computer")];
const gets = () => mocks.apiJson.mock.calls.filter((one) => one[1] === "GET");
const posts = () => mocks.apiJson.mock.calls.filter((one) => one[1] === "POST").map((one) => one[3]);
const flush = async () => { await act(async () => { for (let i = 0; i < 6; i++) await Promise.resolve(); }); };
const pass = async (ms: number) => { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); };
interface Props { sessionId?: number; items?: TranscriptItem[]; turnActive?: boolean; shown?: boolean }
function Harness({ sessionId = 7, items = used, turnActive = false, shown = true }: Props) {
  const computer = useChatComputer({ sessionId, gatewaySessionId: `chat-${sessionId}`, items, turnActive, shown });
  return <ComputerCard computer={computer} turnActive={turnActive} />;
}
const render = async (props: Props = {}) => { await act(async () => root.render(<Harness {...props} />)); await flush(); };
const button = (name: string) => [...container.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name);
const press = async (name: string) => { await act(async () => button(name)!.click()); await flush(); };
const card = () => container.querySelector("[data-computer-card]");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  resetComputerEndpointMemory();
  refuse = null;
  live = { ...closed, open: true, app: "Notlar", window: "Liste", doing: "press", done: true, name: "Yeni not" };
  mocks.apiJson.mockReset().mockImplementation(async (_s: string, method: string, _p: string, body?: { action: string }) => {
    if (method === "POST") {
      if (refuse) throw refuse;
      if (body?.action === "take") live = { ...live, control: true };
      if (body?.action === "release") live = { ...live, control: false };
      if (body?.action === "end") live = closed;
    }
    return live;
  });
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.useRealTimers(); });

it("never asks in a chat whose bot used no app, nor in one that is not on screen", async () => {
  await render({ items: [call("Browser")] });
  await render({ shown: false });
  await pass(60_000);
  expect(mocks.apiJson).not.toHaveBeenCalled();
  expect(card()).toBeNull();
});

it("says which app and step, and follows it while the turn runs", async () => {
  await render({ turnActive: true });
  expect(card()?.textContent).toContain("Notlar · Liste");
  expect(card()?.textContent).toContain("Bastı: Yeni not");
  live = { ...live, busy: true, waiting: true };
  await pass(1300);
  expect(card()?.textContent).toContain("bot bekliyor");
  live = closed;
  await render({ turnActive: false });
  const before = gets().length;
  await pass(60_000);
  expect(card()).toBeNull();
  expect(gets()).toHaveLength(before);
});

it("stops the bot and gives the app back", async () => {
  await render({ turnActive: true });
  expect(button("Bu sohbetin uygulama iznini geri al")).toBeUndefined();
  await press("Durdur");
  expect(card()?.textContent).toContain("Bot durdu, uygulama sende");
  expect(button("Durdur")).toBeUndefined();
  await render({ turnActive: false });
  expect(card()?.textContent).toContain("devam etmesi için bir mesaj yaz");
  expect(button("Bu sohbetin uygulama iznini geri al")).toBeUndefined();
  await press("Uygulamayı göster");
  await press("Bota geri ver");
  await press("Bu sohbetin uygulama iznini geri al");
  expect(posts().map((body) => (body as { action: string }).action)).toEqual(["take", "show", "release", "end"]);
  expect(card()).toBeNull();
});

it("shows why something was not done, and nothing of another chat", async () => {
  await render();
  refuse = Object.assign(new Error("409"), { status: 409, body: JSON.stringify({ error: "Uygulama artık açık değil" }) });
  await press("Uygulamayı göster");
  expect(container.querySelector("[role=alert]")?.textContent).toBe("Uygulama artık açık değil");
  live = closed;
  await render({ sessionId: 8 });
  expect(container.textContent).toBe("");
});

it("remembers a gateway without the route", async () => {
  mocks.apiJson.mockRejectedValue(Object.assign(new Error("404"), { status: 404, body: "404 page not found\n" }));
  await render();
  await render({ items: [...used, call("ComputerAct")] });
  await pass(60_000);
  expect(gets()).toHaveLength(1);
});

it("finds the calls and words the steps", () => {
  expect(computerCalls([call("Computer"), call("mcp__amadeus__ComputerAct"), call("mcp__other__Computer"), call("ComputerX")])).toBe(2);
  expect(computerTurn([{ items: used }, { items: [call("Read")] }])).toBe(0);
  expect(computerTurn([{ items: [] }])).toBe(-1);
  const say = (more: object) => computerStepText(parseChatComputer({ ...live, ...more })!);
  expect(say({ busy: true, done: false })).toBe("Basıyor: Yeni not");
  expect(say({ done: false })).toBe("Son adım tamamlanmadı");
  expect(say({ name: "a\n\u202eb" })).not.toMatch(/[\n\u202e]/);
  expect(say({ doing: "constructor", done: true })).toBe("");
  expect(parseChatComputer({ open: "true" })).toBeNull();
});

it("gives each sub-agent that uses an app a card of its own, and stops that one", async () => {
  const helper = (agent: string, computer: boolean) => ({ agent_id: agent, session_id: `rm-1.${agent}`, state: "working", computer }) as unknown as ChatSubagent;
  const cards = document.createElement("div"); container.after(cards);
  const show = async (medea: boolean) => { await act(async () => root.render(<SubagentComputers subagents={[helper("medea", medea), helper("kirke", false)]} agents={[]} sessionId={7} shown cards={cards} />)); await flush(); };
  await show(true);
  expect(cards.querySelectorAll("[data-computer-card]")).toHaveLength(1);
  expect(cards.textContent).toContain("medea · Notlar");
  expect(gets().every((one) => String(one[2]).includes("rm-1.medea"))).toBe(true);
  await act(async () => [...cards.querySelectorAll("button")].find((b) => b.textContent === "Durdur")!.click()); await flush();
  expect(posts()).toEqual([{ session_id: live.session_id, action: "take" }]);
  await show(false);
  expect(cards.childElementCount).toBe(0);
  cards.remove();
});
