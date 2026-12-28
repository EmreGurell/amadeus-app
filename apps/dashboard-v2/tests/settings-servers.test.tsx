import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsServers, testSummary } from "@/components/app/settings-servers";
import { connectionClient, resetServersForTests, type ServerList } from "@/lib/connection-client";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
let root: Root, container: HTMLDivElement;
let current: ServerList;
const base = (): ServerList => ({
  servers: [
    { id: "a1", name: "Atölye", url: "https://amadeus.example.test", signed_in: true },
    { id: "b2", name: "Ev", url: "https://home.example.test:8443", signed_in: false },
  ],
  default_env: "local",
});
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  current = base();
  resetServersForTests();
  vi.spyOn(connectionClient, "list").mockImplementation(async () => current);
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; vi.restoreAllMocks(); });

const button = (text: string, within: ParentNode = document) => Array.from(within.querySelectorAll("button")).find((item) => item.textContent === text);
const row = (id: string) => document.querySelector<HTMLElement>(`[data-server="${id}"]`)!;
async function render() { await act(async () => { root.render(<SettingsServers />); }); }
async function type(field: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

it("lists this Mac and every saved server by host, never by full address", async () => {
  await render();
  expect(document.body.textContent).toContain("Bu bilgisayar");
  expect(row("a1").textContent).toContain("Atölye");
  expect(row("a1").textContent).toContain("amadeus.example.test");
  expect(row("a1").textContent).toContain("Giriş yapıldı");
  expect(row("b2").textContent).toContain("home.example.test:8443");
  expect(row("b2").textContent).toContain("Giriş gerekli");
  expect(document.body.textContent).not.toContain("https://");
});

it("offers sign-out and Test only for a signed-in server, and sign-in only for a lapsed one", async () => {
  await render();
  expect(button("Test", row("a1"))).toBeDefined();
  expect(button("Çıkış yap", row("a1"))).toBeDefined();
  expect(button("Giriş yap", row("a1"))).toBeUndefined();
  expect(button("Giriş yap", row("b2"))).toBeDefined();
  expect(button("Test", row("b2"))).toBeUndefined();
});

it("signs a lapsed server in through the browser, and can be cancelled", async () => {
  const signIn = vi.spyOn(connectionClient, "signIn").mockReturnValue(new Promise(() => {}));
  const cancel = vi.spyOn(connectionClient, "cancel").mockResolvedValue(undefined);
  await render();
  await act(async () => { button("Giriş yap", row("b2"))!.click(); });
  expect(signIn).toHaveBeenCalledWith("b2", expect.stringMatching(/^[0-9a-f]{32}$/));
  expect(row("b2").querySelector('[role="status"]')?.textContent).toContain("sunucu hesabınla giriş yap");
  await act(async () => { button("Vazgeç", row("b2"))!.click(); });
  expect(cancel).toHaveBeenCalledWith(signIn.mock.calls[0][1]);
});

it("adds a server with an optional name and shows the answer's list", async () => {
  const add = vi.spyOn(connectionClient, "add").mockImplementation(async () => {
    current = { ...current, servers: [...current.servers, { id: "c3", name: "Docker", url: "http://localhost:3200", signed_in: true }] };
    return current;
  });
  await render();
  await act(async () => { button("Sunucu ekle")!.click(); });
  await type(document.querySelector<HTMLInputElement>('input[placeholder="amadeus.example.com"]')!, "localhost:3200");
  await type(document.querySelector<HTMLInputElement>('input[placeholder="Atölye"]')!, "Docker");
  await act(async () => { button("Tarayıcıda giriş yap")!.click(); });
  expect(add).toHaveBeenCalledWith("localhost:3200", "Docker", expect.stringMatching(/^[0-9a-f]{32}$/));
  expect(row("c3").textContent).toContain("Docker");
});

it("shows the app's short refusal when adding fails, and hides addresses in it", async () => {
  vi.spyOn(connectionClient, "add").mockRejectedValueOnce("Bu adres zaten kayıtlı").mockRejectedValueOnce("connect failed: https://amadeus.example.test:3100");
  await render();
  await act(async () => { button("Sunucu ekle")!.click(); });
  await type(document.querySelector<HTMLInputElement>('input[placeholder="amadeus.example.com"]')!, "amadeus.example.test");
  await type(document.querySelector<HTMLInputElement>('input[placeholder="Atölye"]')!, "Ofis");
  await act(async () => { button("Tarayıcıda giriş yap")!.click(); });
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Bu adres zaten kayıtlı");
  await act(async () => { button("Tarayıcıda giriş yap")!.click(); });
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Sunucuya giriş yapılamadı. Yeniden dene.");
});

it("renames a server", async () => {
  const rename = vi.spyOn(connectionClient, "rename").mockImplementation(async (id, name) => {
    current = { ...current, servers: current.servers.map((server) => server.id === id ? { ...server, name } : server) };
    return current;
  });
  await render();
  await act(async () => { button("Adı değiştir", row("a1"))!.click(); });
  await type(document.querySelector<HTMLInputElement>('input[aria-label="Sunucu adı"]')!, "Ofis");
  await act(async () => { button("Kaydet", row("a1"))!.click(); });
  expect(rename).toHaveBeenCalledWith("a1", "Ofis");
  expect(row("a1").textContent).toContain("Ofis");
});

it("removes a server only after confirmation, and says the server itself is untouched", async () => {
  const remove = vi.spyOn(connectionClient, "remove").mockImplementation(async (id) => {
    current = { ...current, servers: current.servers.filter((server) => server.id !== id) };
    return current;
  });
  await render();
  await act(async () => { button("Kaldır", row("a1"))!.click(); });
  expect(remove).not.toHaveBeenCalled();
  expect(document.body.textContent).toContain("Sunucudaki hesap ve sohbetler silinmez");
  const confirm = Array.from(document.querySelectorAll("button")).filter((item) => item.textContent === "Kaldır").at(-1)!;
  await act(async () => { confirm.click(); });
  expect(remove).toHaveBeenCalledWith("a1");
  expect(document.querySelector('[data-server="a1"]')).toBeNull();
});

it("signs out of a server without removing it", async () => {
  const signOut = vi.spyOn(connectionClient, "signOut").mockImplementation(async (id) => {
    current = { ...current, servers: current.servers.map((server) => server.id === id ? { ...server, signed_in: false } : server) };
    return current;
  });
  await render();
  await act(async () => { button("Çıkış yap", row("a1"))!.click(); });
  expect(signOut).toHaveBeenCalledWith("a1");
  expect(row("a1").textContent).toContain("Giriş gerekli");
});

it("picks the environment new chats start in from this Mac and the signed-in servers only", async () => {
  const setDefault = vi.spyOn(connectionClient, "setDefault").mockImplementation(async (id) => { current = { ...current, default_env: id }; return current; });
  await render();
  const select = document.querySelector<HTMLSelectElement>('select[aria-label="Yeni sohbetlerin varsayılan ortamı"]')!;
  expect(Array.from(select.options).map((option) => option.textContent)).toEqual(["Bu bilgisayar", "Atölye"]);
  expect(select.value).toBe("local");
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!.call(select, "a1");
    select.dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(setDefault).toHaveBeenCalledWith("a1");
  expect(row("a1").textContent).toContain("varsayılan");
});

it("falls back to this Mac when the default server's sign-in lapsed", async () => {
  current = { ...base(), default_env: "b2" };
  await render();
  expect(document.querySelector<HTMLSelectElement>('select[aria-label="Yeni sohbetlerin varsayılan ortamı"]')!.value).toBe("local");
  expect(row("b2").textContent).not.toContain("varsayılan");
});

it("tests a server and says which part is wrong", async () => {
  const test = vi.spyOn(connectionClient, "test");
  await render();
  for (const [result, text] of [
    [{ server: true, session: "valid", gateway: true }, "Sunucu, oturum ve sohbet servisi çalışıyor."],
    [{ server: true, session: "valid", gateway: false }, "sohbet servisine ulaşılamıyor"],
    [{ server: true, session: "expired", gateway: false }, "süresi dolmuş"],
    [{ server: false, session: "unknown", gateway: false }, "Sunucuya ulaşılamadı"],
  ] as const) {
    test.mockResolvedValueOnce(result);
    await act(async () => { button("Test", row("a1"))!.click(); });
    expect(test).toHaveBeenLastCalledWith("a1");
    expect(row("a1").querySelector('[role="status"]')?.textContent).toContain(text);
  }
  expect(testSummary({ server: true, session: "none", gateway: false })).toContain("Giriş yap");
});

it("shows a short error when the list cannot be read", async () => {
  vi.mocked(connectionClient.list).mockRejectedValue(new Error("x"));
  await render();
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Sunucu listesi okunamadı.");
});

it("asks for a name when adding, so no chat ever shows a server's address as its label", async () => {
  const add = vi.spyOn(connectionClient, "add");
  await render();
  await act(async () => { button("Sunucu ekle")!.click(); });
  await type(document.querySelector<HTMLInputElement>('input[placeholder="amadeus.example.com"]')!, "localhost:3200");
  const submit = button("Tarayıcıda giriş yap") as HTMLButtonElement;
  expect(submit.disabled).toBe(true);
  expect(document.body.textContent).toContain("adresi değil bu ad görünür");
  await act(async () => { submit.click(); });
  expect(add).not.toHaveBeenCalled();
  await type(document.querySelector<HTMLInputElement>('input[placeholder="Atölye"]')!, "   ");
  expect((button("Tarayıcıda giriş yap") as HTMLButtonElement).disabled).toBe(true);
});
