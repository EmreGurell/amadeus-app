// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { WakeupStrip } from "@/components/app/wakeup-strip";
import { useChatWakeup } from "@/hooks/use-chat-wakeup";
import { publishChatNoticeHint, resetWakeupEndpointMemory, wakeupReasonLine } from "@/lib/chat-wakeup";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let state: ReturnType<typeof useChatWakeup>;

const NOW = new Date("2026-12-13T10:00:00Z");
const at = (minutes: number) => new Date(NOW.getTime() + minutes * 60_000).toISOString().replace(".000Z", "Z");
const pending = (extra: Record<string, unknown> = {}) => ({
  wake_at: at(10), reason: "derleme bitti mi", chain: 1, created_at: at(0), runs_here: true, local: true, ...extra,
});
const body = (wakeup: unknown = pending()) => ({ session_id: "chat-7", wakeup, max_chain: 5 });
const routerMissing = () => Object.assign(new Error("404 page not found"), { status: 404, body: "404 page not found\n" });
const gatewayError = (status: number, error: string) => Object.assign(new Error(error), { status, body: JSON.stringify({ error }) });
const reads = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "GET");
const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST");
async function flush() { await act(async () => { await Promise.resolve(); await Promise.resolve(); }); }

function Harness({ sessionId = 7, gatewaySessionId = "chat-7", cliSessionId = null, turnActive = false }: {
  sessionId?: number | null; gatewaySessionId?: string | null; cliSessionId?: string | null; turnActive?: boolean;
}) {
  state = useChatWakeup({ sessionId, gatewaySessionId, cliSessionId, turnActive });
  return <WakeupStrip wakeup={state} />;
}
const render = async (props: Parameters<typeof Harness>[0] = {}) => { await act(async () => root.render(<Harness {...props} />)); await flush(); };
const strip = () => container.querySelector<HTMLElement>("[data-wakeup-strip]");
const cancelButton = () => container.querySelector<HTMLButtonElement>("button[aria-label='Uyandırmayı iptal et']");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  vi.setSystemTime(NOW);
  resetWakeupEndpointMemory();
  mocks.apiJson.mockReset().mockResolvedValue(body());
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.useRealTimers(); });

it("draws a thin status strip for a chat with a pending wakeup, and nothing for one without", async () => {
  await render();
  expect(reads().map((call) => call[2])).toEqual(["/v1/chat/wakeup?session_id=chat-7"]);
  expect(strip()?.getAttribute("role")).toBe("status");
  expect(strip()?.textContent).toMatch(/^Uyandırma kuruldu: \d{2}:\d{2} · derleme bitti mi/);
  expect(cancelButton()?.textContent).toContain("İptal");
  await act(async () => root.unmount());
  root = createRoot(container);
  mocks.apiJson.mockResolvedValue(body(null));
  await render({ sessionId: 8, gatewaySessionId: "chat-8" });
  expect(strip()).toBeNull();
});

it("says the date too when the wakeup is not today", async () => {
  mocks.apiJson.mockResolvedValue(body(pending({ wake_at: at(60 * 20) })));
  await render();
  expect(strip()?.textContent).toMatch(/Uyandırma kuruldu: \d{1,2} [^\d\s]+ \d{2}:\d{2} · /);
});

it("reads nothing for a draft or a chat with no gateway identity", async () => {
  await render({ sessionId: null, gatewaySessionId: null });
  await render({ sessionId: 9, gatewaySessionId: null, cliSessionId: null });
  expect(reads()).toHaveLength(0);
  expect(strip()).toBeNull();
});

it("draws no strip, shows no error and asks no second time when the gateway has no such route", async () => {
  mocks.apiJson.mockRejectedValue(routerMissing());
  await render();
  expect(strip()).toBeNull();
  expect(state.error).toBeNull();
  await act(async () => root.unmount());
  root = createRoot(container);
  await render({ sessionId: 8, gatewaySessionId: "chat-8" });
  await render({ sessionId: 8, gatewaySessionId: "chat-8", turnActive: true });
  await render({ sessionId: 8, gatewaySessionId: "chat-8", turnActive: false });
  expect(reads()).toHaveLength(1);
});

it("renders the model's reason as plain one-line text: no markup, no link, no line break, at most 200 characters", async () => {
  const reason = `<b>kalın</b> [x](http://kötü.example)\nikinci satır ${"u".repeat(400)}`;
  mocks.apiJson.mockResolvedValue(body(pending({ reason })));
  await render();
  const line = strip()!;
  expect(line.querySelector("b, a, br")).toBeNull();
  expect(line.textContent).toContain("<b>kalın</b> [x](http://kötü.example) ikinci satır");
  const shown = line.querySelector("[data-wakeup-reason]")!.textContent!;
  expect(shown).not.toMatch(/[\n\r]/);
  expect([...shown].length).toBeLessThanOrEqual(200);
  expect(wakeupReasonLine("a\n‮b")).toBe("a b");
});

it("asks nothing while it waits: zero requests until the wakeup's time, then one read, and the strip goes", async () => {
  await render();
  expect(reads()).toHaveLength(1);
  await act(async () => { await vi.advanceTimersByTimeAsync(9 * 60_000); });
  expect(reads()).toHaveLength(1);
  expect(strip()).not.toBeNull();
  mocks.apiJson.mockResolvedValue(body(null));
  await act(async () => { await vi.advanceTimersByTimeAsync(2 * 60_000); });
  expect(reads()).toHaveLength(2);
  expect(strip()).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(60 * 60_000); });
  expect(reads()).toHaveLength(2);
});

it("a read at wake time that still names a wakeup in the past does not draw it and does not poll", async () => {
  await render();
  mocks.apiJson.mockResolvedValue(body(pending()));
  await act(async () => { await vi.advanceTimersByTimeAsync(11 * 60_000); });
  expect(reads()).toHaveLength(2);
  expect(strip()).toBeNull();
  await act(async () => { await vi.advanceTimersByTimeAsync(60 * 60_000); });
  expect(reads()).toHaveLength(2);
});

it("a wakeup that chains on (a new, later wake_at) draws the strip again", async () => {
  await render();
  mocks.apiJson.mockResolvedValue(body(pending({ wake_at: at(40), chain: 2 })));
  await act(async () => { await vi.advanceTimersByTimeAsync(11 * 60_000); });
  expect(strip()?.textContent).toContain("derleme bitti mi");
  expect(reads()).toHaveLength(2);
});

it("reads again when the chat's turn ends and when a notice arrives for the chat, and for no other chat", async () => {
  await render();
  await render({ turnActive: true });
  expect(reads()).toHaveLength(1);
  await render({ turnActive: false });
  expect(reads()).toHaveLength(2);
  await act(async () => { publishChatNoticeHint(99); });
  await flush();
  expect(reads()).toHaveLength(2);
  mocks.apiJson.mockResolvedValue(body(pending({ wake_at: at(30) })));
  await act(async () => { publishChatNoticeHint(7); });
  await flush();
  expect(reads()).toHaveLength(3);
});

it("cancels through the endpoint: the button is locked meanwhile, then the strip goes", async () => {
  await render();
  let finish!: (value: unknown) => void;
  mocks.apiJson.mockImplementation((_t: string, method: string) => method === "POST" ? new Promise((resolve) => { finish = resolve; }) : Promise.resolve(body()));
  await act(async () => { cancelButton()!.click(); });
  expect(posts()).toHaveLength(1);
  expect(posts()[0]!.slice(1, 4)).toEqual(["POST", "/v1/chat/wakeup", { session_id: "chat-7", action: "cancel" }]);
  expect(cancelButton()!.disabled).toBe(true);
  await act(async () => { cancelButton()!.click(); });
  expect(posts()).toHaveLength(1);
  await act(async () => { finish(body(null)); });
  await flush();
  expect(strip()).toBeNull();
});

it("a failed cancel keeps the strip and says why on one line", async () => {
  await render();
  mocks.apiJson.mockImplementation((_t: string, method: string) => method === "POST"
    ? Promise.reject(gatewayError(503, "Uyandırma iptal edilemedi")) : Promise.resolve(body()));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(strip()).not.toBeNull();
  expect(strip()!.textContent).toContain("Uyandırma iptal edilemedi");
  expect(cancelButton()!.disabled).toBe(false);
});

it("a cancel that lost the race to the wakeup's start shows the gateway's answer and reads the strip again", async () => {
  await render();
  mocks.apiJson.mockImplementation((_t: string, method: string) => method === "POST"
    ? Promise.reject(gatewayError(409, "Uyandırma şu an başlıyor")) : Promise.resolve(body(null)));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(reads()).toHaveLength(2);
  expect(state.error).toBe("Uyandırma şu an başlıyor");
  // The wakeup is gone from the strip; the gateway's line stays, without the button.
  expect(strip()?.textContent).toBe("Uyandırma şu an başlıyor");
  expect(cancelButton()).toBeNull();
});

it("a cancel with nothing to cancel (404 from the gateway) just clears the strip", async () => {
  await render();
  mocks.apiJson.mockImplementation((_t: string, method: string) => method === "POST"
    ? Promise.reject(gatewayError(404, "Bu sohbette bekleyen uyandırma yok")) : Promise.resolve(body(null)));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(strip()).toBeNull();
});

it("an answer for a chat the screen has left is dropped", async () => {
  let resolve!: (value: unknown) => void;
  mocks.apiJson.mockReset().mockImplementationOnce(() => new Promise((done) => { resolve = done; }));
  await render();
  mocks.apiJson.mockResolvedValue(body(null));
  await render({ sessionId: 8, gatewaySessionId: "chat-8" });
  await act(async () => { resolve(body()); });
  await flush();
  expect(strip()).toBeNull();
});

it("under StrictMode (effects set up twice) the strip is still drawn, with at most 2 reads", async () => {
  await act(async () => root.render(<StrictMode><Harness /></StrictMode>));
  await flush();
  expect(strip()?.textContent).toMatch(/^Uyandırma kuruldu: /);
  expect(reads().length).toBeLessThanOrEqual(2);
});

it("a cancel answered after the component is gone writes nothing and logs nothing", async () => {
  const errors = vi.spyOn(console, "error").mockImplementation(() => {});
  await render();
  let answer!: (value: unknown) => void;
  mocks.apiJson.mockImplementationOnce(() => new Promise((done) => { answer = done; }));
  await act(async () => { void state.cancel(); });
  const before = mocks.apiJson.mock.calls.length;
  await act(async () => root.unmount());
  root = createRoot(container);
  await act(async () => { answer(body(null)); });
  await flush();
  expect(mocks.apiJson.mock.calls.length).toBe(before);
  expect(errors).not.toHaveBeenCalled();
  errors.mockRestore();
});

it("hints that arrive while a read is out are joined: one follow-up read, not one per hint", async () => {
  await render();
  const before = reads().length;
  await act(async () => { for (let count = 0; count < 5; count += 1) publishChatNoticeHint(7); });
  await flush();
  await flush();
  expect(reads().length - before).toBeLessThanOrEqual(2);
  expect(reads().length - before).toBeGreaterThanOrEqual(1);
});
