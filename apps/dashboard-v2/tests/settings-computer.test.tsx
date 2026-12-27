// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { ComputerSection } from "@/components/app/settings-computer";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async (importOriginal) => ({ ...(await importOriginal<typeof import("@/lib/api")>()), apiJson: mocks.apiJson }));

let root: Root;
let container: HTMLDivElement;
let rules: { apps: { bundle: string; name: string; level: string }[]; agents: string[]; problem: string };
let fail: unknown;
const puts = () => mocks.apiJson.mock.calls.filter((call) => call[1] === "PUT").map((call) => call[3]);
const render = async () => { await act(async () => { root.render(<ComputerSection />); }); };
const button = (name: string) => [...container.querySelectorAll("button")].find((b) => (b.getAttribute("aria-label") ?? b.textContent) === name)!;
const box = (name: string) => [...container.querySelectorAll("label")].find((l) => l.textContent === name)!.querySelector("input")!;
const list = (name: string) => container.querySelector<HTMLSelectElement>(`select[aria-label='${name}']`)!;
const pick = async (name: string, value: string) => { await act(async () => { list(name).value = value; list(name).dispatchEvent(new Event("change", { bubbles: true })); }); };

beforeEach(() => {
  rules = { apps: [{ bundle: "com.apple.Notes", name: "Notlar", level: "view" }], agents: [], problem: "" };
  fail = null;
  mocks.apiJson.mockReset().mockImplementation(async (service: string, method: string, path: string) => {
    if (service === "backend") return [{ id: "hera", name: "Hera", disabled: false }, { id: "kapali", name: "Kapalı bot", disabled: true }];
    if (fail) throw fail;
    if (path === "/v1/computer/apps") return { apps: [{ bundle: "com.apple.Notes", name: "Notlar" }, { bundle: "com.apple.mail", name: "Mail" }] };
    if (method === "PUT") return rules;
    return rules;
  });
  container = document.createElement("div"); document.body.appendChild(container);
  root = createRoot(container); globalThis.IS_REACT_ACT_ENVIRONMENT = true;
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; });

it("opens the computer to a bot, and gives, changes and takes back an app", async () => {
  await render();
  expect(box("Hera").checked).toBe(false);
  await act(async () => { box("Hera").click(); });
  expect([...list("Uygulama").options].map((o) => o.textContent)).toEqual(["Uygulama seç…", "Mail"]);
  expect(button("Ekle").disabled).toBe(true);
  await pick("Uygulama", "com.apple.mail");
  await pick("İzin", "control");
  await act(async () => { button("Ekle").click(); });
  await pick("Notlar izni", "blocked");
  await act(async () => { button("Notlar kuralını kaldır").click(); });
  expect(puts()).toEqual([{ agent: "hera", allowed: true }, { app: "com.apple.mail", level: "control" }, { app: "com.apple.Notes", level: "blocked" }, { app: "com.apple.Notes", level: "ask" }]);
});

it("says why it does not work, and is not there with an older gateway", async () => {
  rules.problem = "CuaDriver kurulu değil";
  await render();
  expect(container.querySelector("[role=alert]")?.textContent).toBe("Şu an çalışmaz: CuaDriver kurulu değil");
  await act(async () => root.unmount());
  root = createRoot(container);
  fail = Object.assign(new Error("404"), { status: 404, body: "404 page not found\n" });
  await render();
  expect(container.textContent).toBe("");
});

it("shows the permission a disabled or a deleted bot still has, and takes it back with the rest", async () => {
  rules.agents = ["kapali", "eski-bot"];
  await render();
  expect(container.querySelector("[data-bot-summary]")?.textContent).toBe("Kapalı bot, eski-bot");
  expect(box("Kapalı botdevre dışı").checked).toBe(true);
  await act(async () => { button("Hepsini kaldır").click(); await Promise.resolve(); });
  expect(puts()).toEqual([{ agent: "kapali", allowed: false }, { agent: "eski-bot", allowed: false }]);
});
