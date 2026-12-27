import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsAccount } from "@/components/app/settings-account";
import { authProviderClient, type AccountView } from "@/lib/auth-provider-client";

const desktop = vi.hoisted(() => ({ local: false, setUsername: vi.fn(), setLinkedProviders: vi.fn() }));
vi.mock("@/components/app/auth-boundary", () => ({
  useDesktopAuth: () => ({ user: { kind: "user", id: "test-user", name: "deneme" }, logout: vi.fn(), busy: false,
    local: desktop.local, setUsername: desktop.setUsername, setLinkedProviders: desktop.setLinkedProviders }),
}));

let root: Root, host: HTMLDivElement;
const base: AccountView = { id: "test-user", username: "deneme", has_password: true, providers: [] };
async function click(text: string) {
  const button = Array.from(document.querySelectorAll("button")).find((item) => item.textContent === text)!;
  await act(async () => button.click());
}
async function render() { await act(async () => root.render(<SettingsAccount />)); }
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  desktop.local = false; desktop.setUsername.mockReset();
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: true, backend: true });
  vi.spyOn(authProviderClient, "options").mockResolvedValue({ google: true, github: true });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); document.body.innerHTML = ""; vi.restoreAllMocks(); vi.useRealTimers(); });

it("links GitHub through a link-intent device flow and refreshes the account", async () => {
  vi.useFakeTimers();
  const account = vi.spyOn(authProviderClient, "account").mockResolvedValueOnce(base)
    .mockResolvedValue({ ...base, providers: [{ provider: "github", handle: "octo" }] });
  vi.spyOn(authProviderClient, "start").mockResolvedValue({ flow_id: "f", user_code: "ABCD-1234", verification_uri: "https://github.com/login/device", expires_in: 900, interval: 5 });
  const poll = vi.spyOn(authProviderClient, "poll").mockResolvedValue({ status: "linked" });
  await render(); await click("GitHub'ı bağla");
  expect(authProviderClient.start).toHaveBeenCalledWith("github", "link");
  await act(async () => { await vi.advanceTimersByTimeAsync(5_000); });
  expect(poll).toHaveBeenCalledWith("github", "f", true);
  expect(account).toHaveBeenCalledTimes(2);
  expect(host.textContent).toContain("Bağlı. Giriş ekranında GitHub ile devam edebilirsin.");
  // The handle can be a real name on a screen recording.
  expect(host.textContent).not.toContain("octo");
});

it("explains why the last sign-in method cannot be removed", async () => {
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ ...base, has_password: false, providers: [{ provider: "github", handle: null }] });
  vi.spyOn(authProviderClient, "unlink").mockRejectedValue("Kimlik doğrulama işlemi başarısız (HTTP 409)");
  await render();
  expect(host.textContent).toContain("Bu hesabın parolası yok");
  await click("Bağlantıyı kaldır");
  expect(authProviderClient.unlink).toHaveBeenCalledWith("github");
  expect(host.textContent).toContain("Önce bir parola belirle");
});

it("sets a first password without asking for a current one", async () => {
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ ...base, has_password: false });
  const set = vi.spyOn(authProviderClient, "setPassword").mockResolvedValue(undefined);
  await render(); await click("Parola belirle");
  const fields = Array.from(document.querySelectorAll<HTMLInputElement>('[role="dialog"] input'));
  expect(fields).toHaveLength(2);
  for (const field of fields) {
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, "test-only-passphrase");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
  }
  await act(async () => { document.querySelector('[role="dialog"] form')!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
  expect(set).toHaveBeenCalledExactlyOnceWith("test-only-passphrase", null);
});

it("sets Google up from this Mac's client, then links it through the browser flow", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: false });
  const importConfig = vi.spyOn(authProviderClient, "googleImport").mockResolvedValue({ client: true, backend: true });
  vi.spyOn(authProviderClient, "account").mockResolvedValueOnce(base).mockResolvedValue({ ...base, providers: [{ provider: "google", handle: null }] });
  const signIn = vi.spyOn(authProviderClient, "googleSignIn").mockResolvedValue({ status: "linked" });
  await render();
  await click("Google girişini ayarla");
  expect(importConfig).toHaveBeenCalledOnce();
  await click("Google'ı bağla");
  expect(signIn).toHaveBeenCalledWith(expect.stringMatching(/^[0-9a-f]{32}$/), "link");
  expect(host.textContent).toContain("Bağlı. Giriş ekranında Google ile devam edebilirsin.");
});

it("shows a Google link that completed after the user pressed Vazgeç", async () => {
  vi.spyOn(authProviderClient, "account").mockResolvedValueOnce(base).mockResolvedValue({ ...base, providers: [{ provider: "google", handle: null }] });
  let resolve!: (value: { status: "linked" }) => void;
  vi.spyOn(authProviderClient, "googleSignIn").mockReturnValue(new Promise((done) => { resolve = done; }));
  vi.spyOn(authProviderClient, "cancel").mockResolvedValue(undefined);
  await render(); await click("Google'ı bağla"); await click("Vazgeç");
  await act(async () => { resolve({ status: "linked" }); });
  expect(host.textContent).toContain("Bağlı. Giriş ekranında Google ile devam edebilirsin.");
});

it("offers local Google setup even when the account is already linked", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: true });
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ ...base, providers: [{ provider: "google", handle: null }] });
  const importConfig = vi.spyOn(authProviderClient, "googleImport").mockResolvedValue({ client: true, backend: true });
  await render();
  expect(host.textContent).toContain("bu bilgisayarda Google girişi ayarlı değil");
  await click("Google girişini ayarla");
  expect(importConfig).toHaveBeenCalledOnce();
  expect(host.textContent).toContain("Bağlı. Giriş ekranında Google ile devam edebilirsin.");
});

it("offers only what the server can finish, and keeps a linked one removable", async () => {
  vi.spyOn(authProviderClient, "options").mockResolvedValue({ google: false, github: false });
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ ...base, providers: [{ provider: "github", handle: null }] });
  await render();
  expect(host.textContent).not.toContain("Google"); expect(host.textContent).toContain("GitHub ile giriş");
});

it("this computer's own install shows a name and nothing to sign up for", async () => {
  desktop.local = true;
  const account = vi.spyOn(authProviderClient, "account").mockResolvedValue(base);
  const rename = vi.spyOn(authProviderClient, "rename").mockResolvedValue({ ...base, username: "ada" });
  await render();
  expect(host.textContent).not.toContain("Çıkış yap"); expect(host.textContent).toContain("Hesap açman ya da giriş yapman gerekmez");
  for (const text of ["Google", "GitHub", "Parola"]) expect(host.textContent).not.toContain(text);
  expect(account).not.toHaveBeenCalled(); expect(authProviderClient.options).not.toHaveBeenCalled();
  await click("Adı değiştir");
  const field = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, " Ada ");
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => { document.querySelector('[role="dialog"] form')!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
  expect(rename).toHaveBeenCalledExactlyOnceWith("ada");
  expect(desktop.setUsername).toHaveBeenCalledWith("ada");
});
