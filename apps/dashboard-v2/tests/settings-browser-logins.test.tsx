// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { BrowserLoginsSection } from "@/components/app/settings-browser-logins";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));
vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });

let root: Root;
let container: HTMLDivElement;
let logins: Record<string, unknown>[];
let fail: unknown;
const mail = { site: "posta.com", ask: true, agents: ["brand:claude", "eski-bot"], saved_at: "2026-12-26T10:00:00Z" };
const calls = () => mocks.apiJson.mock.calls.filter((call) => call[0] === "gateway" && call[1] !== "GET").map((call) => call.slice(1, 4));
const render = async () => { await act(async () => { root.render(<BrowserLoginsSection />); }); };
const button = (name: string) => [...container.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name)!;
const box = (name: string) => [...container.querySelectorAll("label")].find((l) => l.textContent === name)!.querySelector("input")!;

beforeEach(() => {
  logins = [mail];
  fail = null;
  mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, path: string, body?: Record<string, unknown>) => {
    if (service === "backend") return [{ id: "hera", name: "Hera", disabled: false }, { id: "kapali", name: "Kapalı bot", disabled: true }];
    if (method === "DELETE" && path.endsWith("all=1")) { fail = null; logins = []; }
    if (fail) throw fail;
    if (method === "DELETE") logins = logins.filter((one) => !path.endsWith(`site=${one.site}`));
    if (method === "PUT") logins = logins.map((one) => {
      if (one.site !== body!.site) return one;
      if ("ask" in body!) return { ...one, ask: body!.ask };
      const rest = (one.agents as string[]).filter((id) => id !== body!.agent);
      return { ...one, agents: body!.allowed ? [...rest, body!.agent] : rest };
    });
    return { logins };
  });
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("lists the sites with who may use them, and changes asking and the bots", async () => {
  await render();
  expect(container.textContent).toContain("posta.com");
  expect(container.textContent).toContain("Kaydedildi: 26 Aralık 2026");
  expect(container.querySelector("[data-bot-summary]")?.textContent).toBe("Claude (botsuz sohbet), eski-bot");
  // A disabled bot is there too: what it may do counts again once it is enabled.
  expect(container.textContent).toContain("Kapalı botdevre dışı");
  await act(async () => { button("posta.com: girerken sor").click(); });
  await act(async () => { box("Hera").click(); });
  await act(async () => { box("eski-bot").click(); });
  expect(calls()).toEqual([
    ["PUT", "/v1/browser/logins", { site: "posta.com", ask: false }],
    ["PUT", "/v1/browser/logins", { site: "posta.com", agent: "hera", allowed: true }],
    ["PUT", "/v1/browser/logins", { site: "posta.com", agent: "eski-bot", allowed: false }],
  ]);
  expect(button("posta.com: girerken sor").getAttribute("aria-checked")).toBe("false");
  expect(container.querySelector("[data-bot-summary]")?.textContent).toBe("Claude (botsuz sohbet), Hera");
});

it("forgets one, and all only after a second word", async () => {
  logins = [mail, { ...mail, site: "banka.com" }];
  await render();
  await act(async () => { button("banka.com girişini unut").click(); });
  expect(container.textContent).not.toContain("banka.com");
  await act(async () => { button("Hepsini unut").click(); });
  expect(calls()).toHaveLength(1);
  await act(async () => { button("Evet, sil").click(); });
  expect(calls()).toEqual([["DELETE", "/v1/browser/logins?site=banka.com"], ["DELETE", "/v1/browser/logins?all=1"]]);
  expect(container.textContent).toBe("");
});

it("says why the list does not open, and can still forget everything", async () => {
  fail = Object.assign(new Error("x"), { status: 409, body: '{"error":"Kayıtlı girişler açılamadı; anahtarlık kilitli olabilir"}' });
  await render();
  expect(container.querySelector("[role=alert]")?.textContent).toContain("anahtarlık kilitli olabilir");
  await act(async () => { button("Hepsini unut").click(); });
  await act(async () => { button("Evet, sil").click(); });
  expect(container.textContent).toBe("");
});

it("keeps the list and says so when a change is refused", async () => {
  await render();
  fail = new Error("koptu");
  await act(async () => { button("posta.com: girerken sor").click(); });
  expect(container.querySelector("[role=alert]")?.textContent).toBe("Kaydedilemedi, tekrar dene.");
  expect(button("posta.com: girerken sor").getAttribute("aria-checked")).toBe("true");
});

it("is not there with a gateway that has no browser", async () => {
  fail = Object.assign(new Error("404"), { status: 404, body: "404 page not found\n" });
  await render();
  expect(container.textContent).toBe("");
});
