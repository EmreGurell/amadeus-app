// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { BrowserRulesSection } from "@/components/app/settings-browser-rules";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let rules: { blocked: string[]; off_agents: string[] };
let fail: unknown;
const puts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "PUT").map((call) => call[3]);
const render = async () => { await act(async () => { root.render(<BrowserRulesSection />); }); };
const button = (name: string) => [...container.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name)!;
const box = (name: string) => [...container.querySelectorAll("label")].find((l) => l.textContent === name)!.querySelector("input")!;
const field = () => container.querySelector<HTMLInputElement>("input[aria-label='Yasaklanacak site']")!;
const type = async (value: string) => { await act(async () => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field(), value);
  field().dispatchEvent(new Event("input", { bubbles: true }));
}); };

beforeEach(() => {
  rules = { blocked: ["banka.com"], off_agents: ["hera"] };
  fail = null;
  mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, _path: string, body?: Record<string, unknown>) => {
    if (service === "backend") return [{ id: "hera", name: "Hera", disabled: false }];
    if (fail) throw fail;
    if (method === "PUT" && body?.site) rules = { ...rules, blocked: [...rules.blocked.filter((one) => one !== body.site), ...(body.blocked ? [body.site as string] : [])] };
    if (method === "PUT" && body?.agent) rules = { ...rules, off_agents: [...rules.off_agents.filter((one) => one !== body.agent), ...(body.allowed ? [] : [body.agent as string])] };
    return rules;
  });
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("gives and takes the browser, and closes and opens sites", async () => {
  await render();
  expect(box("Hera").checked).toBe(false);
  expect(box("Claude (botsuz sohbet)").checked).toBe(true);
  await act(async () => { box("Hera").click(); });
  await act(async () => { box("Codex (botsuz sohbet)").click(); });
  expect(button("Yasakla").disabled).toBe(true);
  await type(" ornek.com ");
  await act(async () => { button("Yasakla").click(); });
  expect(field().value).toBe("");
  await act(async () => { button("banka.com yasağını kaldır").click(); });
  expect(puts()).toEqual([{ agent: "hera", allowed: true }, { agent: "brand:codex", allowed: false }, { site: "ornek.com", blocked: true }, { site: "banka.com", blocked: false }]);
  expect([...container.querySelectorAll("li:has(button)")].map((li) => li.textContent)).toEqual(["ornek.com"]);
});

it("says who may in one line, and gives or takes it all at once", async () => {
  rules = { ...rules, off_agents: ["hera", "brand:antigravity"] }; // a chat on any of the three programs can be kept out
  await render();
  const summary = () => container.querySelector("[data-bot-summary]")?.textContent;
  expect(container.querySelector("details")!.open).toBe(false);
  expect(summary()).toBe("Claude (botsuz sohbet), Codex (botsuz sohbet)");
  await act(async () => { button("Hepsini seç").click(); });
  expect(summary()).toBe("Bütün botlar");
  await act(async () => { button("Hepsini kaldır").click(); });
  expect(summary()).toBe("Hiçbiri");
  expect(puts()).toEqual([...["brand:antigravity", "hera"].map((agent) => ({ agent, allowed: true })), ...["brand:claude", "brand:codex", "brand:antigravity", "hera"].map((agent) => ({ agent, allowed: false }))]);
});

it("reads the rules again when only some of the bots could be saved", async () => {
  await render();
  const answer = mocks.apiJson.getMockImplementation()!;
  let left = 1;
  mocks.apiJson.mockImplementation(async (...args: unknown[]) => { if (args[1] === "PUT" && left-- <= 0) throw new Error("koptu"); return answer(...args); });
  await act(async () => { button("Hepsini kaldır").click(); });
  expect(box("Claude (botsuz sohbet)").checked).toBe(false);
  expect(box("Codex (botsuz sohbet)").checked).toBe(true);
  expect(container.querySelector("[role=alert]")?.textContent).toBe("Kaydedilemedi, tekrar dene.");
});

it("keeps what was typed when it is no site, and says why", async () => {
  await render();
  await type("com");
  fail = Object.assign(new Error("x"), { status: 400, body: '{"error":"Geçerli bir site yaz, örneğin ornek.com"}' });
  await act(async () => { button("Yasakla").click(); });
  expect(field().value).toBe("com");
  expect(container.querySelector("[role=alert]")?.textContent).toBe("Geçerli bir site yaz, örneğin ornek.com");
});

it("is not there with an older gateway, and says when the rules cannot be read", async () => {
  fail = Object.assign(new Error("404"), { status: 404, body: "404 page not found\n" });
  await render();
  expect(container.textContent).toBe("");
  await act(async () => root.unmount());
  root = createRoot(container);
  fail = Object.assign(new Error("x"), { status: 409, body: '{"error":"Tarayıcı kuralları okunamadı"}' });
  await render();
  expect(container.querySelector("[role=alert]")?.textContent).toContain("Tarayıcı kuralları okunamadı");
});
