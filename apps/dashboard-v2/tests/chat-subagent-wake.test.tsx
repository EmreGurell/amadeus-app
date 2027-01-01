// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { WakeupStrip } from "@/components/app/wakeup-strip";
import { useChatWakeup } from "@/hooks/use-chat-wakeup";
import { parseChatWakeupResponse, resetWakeupEndpointMemory } from "@/lib/chat-wakeup";
import { wakeupOpener } from "@/lib/chat-turn-recovery";

// H6.1d: the strip for sub-agent results that will wake the chat once it is idle.

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let state: ReturnType<typeof useChatWakeup>;

const NOW = new Date("2026-12-15T10:00:00Z");
const waiting = { count: 2, since: "2026-12-15T09:59:50Z" };
const answer = (subagent: unknown, wakeup: unknown = null) => ({ session_id: "chat-7", wakeup, subagent, max_chain: 5 });
const reads = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "GET");
const posts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "POST");
async function flush() { await act(async () => { await Promise.resolve(); await Promise.resolve(); }); }

function Harness({ turnActive = false }: { turnActive?: boolean }) {
  state = useChatWakeup({ sessionId: 7, gatewaySessionId: "chat-7", cliSessionId: null, turnActive });
  return <WakeupStrip wakeup={state} />;
}
const render = async (props: { turnActive?: boolean } = {}) => { await act(async () => root.render(<Harness {...props} />)); await flush(); };
const strip = () => container.querySelector<HTMLElement>("[data-wakeup-strip]");
const row = () => container.querySelector<HTMLElement>("[data-subagent-wake]");
const cancelButton = () => container.querySelector<HTMLButtonElement>("button[aria-label='Yardımcı bot sonucu uyandırmasını iptal et']");

beforeEach(() => {
  vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
  vi.setSystemTime(NOW);
  resetWakeupEndpointMemory();
  mocks.apiJson.mockReset().mockResolvedValue(answer(waiting));
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.useRealTimers(); });

it("parses the sub-agent field: a count above zero, else none", () => {
  expect(parseChatWakeupResponse(answer(waiting))?.subagent).toEqual(waiting);
  expect(parseChatWakeupResponse(answer(null))?.subagent).toBeNull();
  expect(parseChatWakeupResponse(answer({ count: 0, since: "" }))?.subagent).toBeNull();
  expect(parseChatWakeupResponse(answer({ count: "2" }))?.subagent).toBeNull();
  // An older gateway sends no such field at all.
  expect(parseChatWakeupResponse({ session_id: "chat-7", wakeup: null, max_chain: 5 })?.subagent).toBeNull();
});

it("draws the waiting line with a cancel only while results wait, and nothing otherwise", async () => {
  await render();
  expect(row()?.textContent).toContain("Yardımcı bot sonucu bekleniyor: sohbet boşalınca devam edecek");
  expect(cancelButton()?.textContent).toContain("İptal");
  await act(async () => root.unmount());
  root = createRoot(container);
  mocks.apiJson.mockResolvedValue(answer(null));
  await render();
  expect(strip()).toBeNull();
});

it("looks again every few seconds while results wait, and stops when none do", async () => {
  await render();
  expect(reads()).toHaveLength(1);
  mocks.apiJson.mockResolvedValue(answer(null));
  await act(async () => { vi.advanceTimersByTime(5000); });
  await flush();
  expect(reads()).toHaveLength(2);
  expect(strip()).toBeNull();
  await act(async () => { vi.advanceTimersByTime(60_000); });
  await flush();
  expect(reads()).toHaveLength(2);
});

it("cancel goes to the endpoint with the sub-agent target and the line goes with its answer", async () => {
  await render();
  mocks.apiJson.mockResolvedValue(answer(null));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(posts()).toHaveLength(1);
  expect(posts()[0]!.slice(1, 4)).toEqual(["POST", "/v1/chat/wakeup", { session_id: "chat-7", action: "cancel", target: "subagent" }]);
  expect(strip()).toBeNull();
});

it("a cancel with nothing left to cancel (404) clears the error and reads again", async () => {
  await render();
  mocks.apiJson.mockRejectedValueOnce(Object.assign(new Error("none"), { status: 404, body: JSON.stringify({ error: "yok" }) }));
  mocks.apiJson.mockResolvedValue(answer(null));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(container.querySelector("[data-wakeup-error]")).toBeNull();
  expect(strip()).toBeNull();
});

it("a failed cancel keeps the line and says why on one line", async () => {
  await render();
  mocks.apiJson.mockRejectedValueOnce(Object.assign(new Error("x"), { status: 503, body: JSON.stringify({ error: "Uyandırma iptal edilemedi" }) }));
  await act(async () => { cancelButton()!.click(); });
  await flush();
  expect(row()).not.toBeNull();
  expect(container.querySelector("[data-wakeup-error]")?.textContent).toBe("Uyandırma iptal edilemedi");
});

it("a background workflow has its own line with a stop, and is looked at again while it runs", async () => {
  const running = { ...answer(null), workflow: { title: "Uzun <b>iş</b>", since: "2026-12-15T09:59:50Z" } };
  mocks.apiJson.mockResolvedValue(running);
  await render();
  const line = () => container.querySelector<HTMLElement>("[data-background-workflow]");
  expect(line()?.textContent).toContain("Arka planda sürüyor: Uzun <b>iş</b>");
  await act(async () => { vi.advanceTimersByTime(15_000); });
  await flush();
  expect(reads()).toHaveLength(2);
  mocks.apiJson.mockResolvedValue(answer(null));
  await act(async () => { container.querySelector<HTMLButtonElement>("button[aria-label='Arka plandaki iş akışını durdur']")!.click(); });
  await flush();
  expect(posts()[0]!.slice(1, 4)).toEqual(["POST", "/v1/chat/wakeup", { session_id: "chat-7", action: "cancel", target: "workflow" }]);
  expect(strip()).toBeNull();
});

it("a recovered sub-agent wake turn gets its own plain opener, only with its own message id", () => {
  expect(wakeupOpener({ auto_resume: "subagent_result" })).toBeNull();
  expect(wakeupOpener({ auto_resume: "subagent_result", client_message_id: "wakeup:0123456789abcdef" })).toBeNull();
  expect(wakeupOpener({ auto_resume: "wakeup", client_message_id: "subagent-wake:0123456789abcdef" })).toBeNull();
  const opener = wakeupOpener({ auto_resume: "subagent_result", client_message_id: "subagent-wake:0123456789abcdef" })!;
  expect(opener).toMatchObject({ id: "subagent-wake:0123456789abcdef", kind: "user", text: "Yardımcı bot sonucu" });
  expect(opener.input).toBeUndefined();
});
