import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AuthScreen, AuthConnectionScreen } from "@/components/app/auth-screen";
import { authProviderClient } from "@/lib/auth-provider-client";

const passphrase = "test-only-passphrase";
let root: Root, host: HTMLDivElement;
const submit = vi.fn(), check = vi.fn(), switchAccount = vi.fn(), copy = vi.fn();
async function render(props: Partial<Parameters<typeof AuthScreen>[0]> = {}) {
  await act(async () => root.render(<AuthScreen setup={false} busy={false} message={null} onSubmit={submit} onCheck={check} {...props} />));
}
async function input(name: string, value: string) {
  const field = host.querySelector<HTMLInputElement>(`input[name="${name}"]`)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function click(text: string) {
  const button = Array.from(document.querySelectorAll("button")).find((item) => item.textContent === text)!;
  await act(async () => button.click());
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  submit.mockReset().mockResolvedValue(undefined); check.mockReset(); switchAccount.mockReset(); copy.mockReset().mockResolvedValue(undefined);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: copy } });
  vi.spyOn(authProviderClient, "options").mockResolvedValue({ google: true, github: true });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.restoreAllMocks(); });

it("puts the providers the server offers before the form", async () => {
  await render();
  expect(host.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap");
  expect(Array.from(host.querySelectorAll("button")).slice(0, 2).map((b) => b.textContent)).toEqual(["Google", "GitHub"]);
  expect(host.querySelector('input[name="password"]')?.getAttribute("autocomplete")).toBe("current-password");
});
it.each([[{ google: false, github: false }], [null]])("shows only the password form when the server offers nothing (%o)", async (options) => {
  if (options) vi.spyOn(authProviderClient, "options").mockResolvedValue(options);
  else vi.spyOn(authProviderClient, "options").mockRejectedValue("old server");
  await render();
  expect(host.textContent).not.toContain("Google"); expect(host.textContent).not.toContain("GitHub"); expect(host.textContent).not.toContain("veya");
  expect(host.querySelector('input[name="password"]')).not.toBeNull();
});
it("keeps login disabled until credentials are present", async () => {
  await render(); const button = host.querySelector<HTMLButtonElement>('button[type="submit"]')!;
  expect(button.disabled).toBe(true); await input("username", "demo"); expect(button.disabled).toBe(true);
  await input("password", "x"); expect(button.disabled).toBe(false);
});
it("renders setup hints and updates both live checklist rules independently", async () => {
  await render({ setup: true });
  expect(host.querySelector("h1")?.textContent).toBe("Amadeus'a hoş geldin");
  expect(host.textContent).toContain("Küçük harf, rakam ve . _ - kullanabilirsin.");
  const rules = () => Array.from(host.querySelectorAll("[data-auth-rule]")).map((e) => e.getAttribute("data-met"));
  expect(rules()).toEqual(["false", "false"]);
  await input("password", passphrase); expect(rules()).toEqual(["true", "false"]);
  await input("password-repeat", passphrase); expect(rules()).toEqual(["true", "true"]);
  await input("password", "short"); expect(rules()).toEqual(["false", "false"]);
});
it.each([
  ["", passphrase, passphrase, true], ["x", passphrase, passphrase, true],
  ["bad name", passphrase, passphrase, true], ["demo", "short", "short", true],
  ["demo", passphrase, "different", true], ["demo", passphrase, passphrase, false],
])("enforces setup disabled rules (case %i)", async (name, password, repeat, disabled) => {
  await render({ setup: true }); await input("username", name as string); await input("password", password as string); await input("password-repeat", repeat as string);
  expect(host.querySelector<HTMLButtonElement>('button[type="submit"]')?.disabled).toBe(disabled);
});
it("submits normalized credentials and clears both password fields", async () => {
  await render({ setup: true }); await input("username", " Demo "); await input("password", passphrase); await input("password-repeat", passphrase);
  await click("Hesap oluştur");
  expect(submit).toHaveBeenCalledExactlyOnceWith("demo", passphrase);
  expect(host.querySelector<HTMLInputElement>('input[name="password"]')?.value).toBe("");
  expect(host.querySelector<HTMLInputElement>('input[name="password-repeat"]')?.value).toBe("");
});
it("disables every authentication control while busy", async () => {
  await render({ busy: true });
  expect(Array.from(host.querySelectorAll<HTMLInputElement>("input")).every((e) => e.disabled)).toBe(true);
  expect(Array.from(host.querySelectorAll<HTMLButtonElement>("button")).every((e) => e.disabled)).toBe(true);
});
it.each([false, true])("renders a credential failure with an invalid password field (setup %s)", async (setup) => {
  await render({ setup, message: "Kullanıcı adı ya da parola hatalı." });
  expect(host.querySelector('[role="alert"]')?.textContent).toBe("Kullanıcı adı ya da parola hatalı.");
  expect(host.querySelector('input[name="password"]')?.getAttribute("aria-invalid")).toBe("true");
});
it.each([
  "Çıkış işlemi tamamen doğrulanamadı. Sunucudaki oturum açık kalmış olabilir.",
  "Bağlantı kurulamadı. Yeniden dene.",
  "Çevrimdışısın. Bağlantını kontrol et.",
])("preserves a non-credential notice without a login attempt (%s)", async (message) => {
  await render({ message });
  const notice = host.querySelector('[role="status"]');
  expect(notice?.textContent).toBe(message);
  expect(notice?.classList.contains("auth-notice")).toBe(true);
  expect(host.querySelector(".auth-error")).toBeNull();
  expect(host.textContent).not.toContain("Kullanıcı adı ya da parola hatalı.");
  const field = host.querySelector('input[name="password"]');
  expect(field?.getAttribute("aria-invalid")).toBe("false");
  expect(field?.getAttribute("aria-describedby")).toBe(notice?.id);
  expect(submit).not.toHaveBeenCalled();
});
it("locks the expired username, focuses password, and allows account switching", async () => {
  await render({ expiredUsername: "demo", onSwitchAccount: switchAccount });
  expect(host.querySelector("h1")?.textContent).toBe("Oturumun sona erdi");
  expect(host.textContent).toContain("Tekrar giriş yap; yazdığın taslak seni bekliyor.");
  const username = host.querySelector<HTMLInputElement>('input[name="username"]')!;
  expect(username.readOnly).toBe(true); expect(username.value).toBe("demo");
  expect(document.activeElement).toBe(host.querySelector('input[name="password"]'));
  expect(host.textContent).not.toContain("Google"); expect(host.textContent).not.toContain("GitHub");
  await click("Başka hesapla giriş yap"); expect(switchAccount).toHaveBeenCalledOnce();
});
it.each([ ["google"], ["github"], ["google", "github"] ])("shows only linked providers on expiry (%s)", async (...providers) => {
  await render({ expiredUsername: "demo", linkedProviders: providers as ("google" | "github")[], onSwitchAccount: switchAccount });
  expect(host.textContent?.includes("Google ile devam et")).toBe(providers.includes("google"));
  expect(host.textContent?.includes("GitHub ile devam et")).toBe(providers.includes("github"));
});
it("explains an unconfigured Google login without starting anything", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: false });
  const signIn = vi.spyOn(authProviderClient, "googleSignIn");
  await render(); await click("Google");
  const dialog = document.querySelector('[role="dialog"]')?.textContent ?? "";
  expect(dialog).toContain("Google girişi ayarlanmadı"); expect(dialog).toContain("Ayarlar > Genel");
  expect(dialog).not.toContain("Bu bilgisayardaki istemciyi kullan");
  expect(signIn).not.toHaveBeenCalled(); expect(submit).not.toHaveBeenCalled();
});
it("offers this Mac's client without a session when the backend already trusts one", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: true });
  const importConfig = vi.spyOn(authProviderClient, "googleImport").mockResolvedValue({ client: true, backend: true });
  vi.spyOn(authProviderClient, "googleSignIn").mockResolvedValue({ status: "not_linked" });
  await render(); await click("Google");
  await click("Bu bilgisayardaki istemciyi kullan");
  expect(importConfig).toHaveBeenCalledOnce();
  expect(authProviderClient.googleSignIn).toHaveBeenCalledWith(expect.any(String), "login");
});
it("does not start Google when the import finishes after the panel was closed", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: false });
  let resolve!: (value: { client: boolean; backend: boolean }) => void;
  vi.spyOn(authProviderClient, "googleImport").mockReturnValue(new Promise((done) => { resolve = done; }));
  const signIn = vi.spyOn(authProviderClient, "googleSignIn");
  await render({ setup: true }); await click("Google");
  await click("Bu bilgisayardaki istemciyi kullan"); await click("Kapat");
  await act(async () => { resolve({ client: true, backend: true }); });
  expect(signIn).not.toHaveBeenCalled();
});
it("first run can adopt this Mac's Google client and continues into the browser flow", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: false, backend: false });
  const importConfig = vi.spyOn(authProviderClient, "googleImport").mockResolvedValue({ client: true, backend: true });
  vi.spyOn(authProviderClient, "googleSignIn").mockResolvedValue({ status: "verified", suggested_username: "amadeus" });
  const setup = vi.spyOn(authProviderClient, "setup").mockResolvedValue({ user: { id: "u", username: "ada" }, expires_at: "2026-11-15T00:00:00Z" });
  const onProviderSession = vi.fn();
  await render({ setup: true, onProviderSession }); await click("Google");
  await click("Bu bilgisayardaki istemciyi kullan");
  expect(importConfig).toHaveBeenCalledOnce();
  expect(authProviderClient.googleSignIn).toHaveBeenCalledWith(expect.any(String), "setup");
  const field = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
  expect(field.value).toBe("amadeus");
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain("Google hesabın doğrulandı");
  await act(async () => { document.querySelector('[role="dialog"] form')!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
  expect(setup).toHaveBeenCalledExactlyOnceWith("google", expect.any(String), "amadeus");
  expect(onProviderSession).toHaveBeenCalledOnce();
});
it("signs in with a configured Google account and tells Rust when the user gives up", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: true, backend: true });
  let resolve!: (value: { status: "pending" }) => void;
  vi.spyOn(authProviderClient, "googleSignIn").mockReturnValue(new Promise((done) => { resolve = done; }));
  const cancel = vi.spyOn(authProviderClient, "cancel").mockResolvedValue(undefined);
  await render(); await click("Google");
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain("Tarayıcıda devam et");
  const flowId = vi.mocked(authProviderClient.googleSignIn).mock.calls[0]![0];
  await click("Vazgeç");
  expect(cancel).toHaveBeenCalledExactlyOnceWith("google", flowId);
  await act(async () => { resolve({ status: "pending" }); });
  expect(document.querySelector('[role="dialog"]')).toBeNull();
});
it("signs in through Google and hands over only the session metadata", async () => {
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: true, backend: true });
  const session = { user: { id: "u", username: "deneme" }, expires_at: "2026-11-15T00:00:00Z" };
  vi.spyOn(authProviderClient, "googleSignIn").mockResolvedValue({ status: "signed_in", ...session });
  const onProviderSession = vi.fn();
  await render({ onProviderSession }); await click("Google");
  expect(onProviderSession).toHaveBeenCalledExactlyOnceWith(session);
});

const flow = { flow_id: "flow-fixture", user_code: "ABCD-1234", verification_uri: "https://github.com/login/device", expires_in: 900, interval: 5 };
const session = { user: { id: "test-user", username: "deneme" }, expires_at: "2026-11-15T00:00:00Z" };
async function advance(ms: number) { await act(async () => { await vi.advanceTimersByTimeAsync(ms); }); }

describe("GitHub device flow", () => {
  beforeEach(() => { vi.useFakeTimers(); });
  afterEach(() => { vi.useRealTimers(); });

  it("shows the code, opens only GitHub, polls at the interval and hands over the session", async () => {
    vi.spyOn(authProviderClient, "start").mockResolvedValue(flow);
    const poll = vi.spyOn(authProviderClient, "poll").mockResolvedValueOnce({ status: "pending" }).mockResolvedValue({ status: "signed_in", ...session });
    const open = vi.spyOn(authProviderClient, "openVerification").mockResolvedValue(undefined);
    const onProviderSession = vi.fn();
    await render({ onProviderSession }); await click("GitHub");
    expect(authProviderClient.start).toHaveBeenCalledWith("github", "login");
    const dialog = () => document.querySelector('[role="dialog"]')?.textContent ?? "";
    expect(dialog()).toContain("ABCD-1234"); expect(dialog()).toContain("Onay bekleniyor");
    await click("GitHub'ı aç"); expect(open).toHaveBeenCalledExactlyOnceWith(flow.verification_uri);
    await click("Kodu kopyala"); expect(copy).toHaveBeenCalledExactlyOnceWith("ABCD-1234");
    await advance(4_999); expect(poll).not.toHaveBeenCalled();
    await advance(1); expect(poll).toHaveBeenCalledWith("github", "flow-fixture", false);
    expect(onProviderSession).not.toHaveBeenCalled();
    await advance(5_000);
    expect(onProviderSession).toHaveBeenCalledExactlyOnceWith(session);
    expect(submit).not.toHaveBeenCalled();
  });

  it("explains an unlinked GitHub account and stops polling when cancelled", async () => {
    vi.spyOn(authProviderClient, "start").mockResolvedValue(flow);
    const poll = vi.spyOn(authProviderClient, "poll").mockResolvedValueOnce({ status: "not_linked" });
    await render(); await click("GitHub"); await advance(5_000);
    expect(document.querySelector('[role="alert"]')?.textContent).toContain("bağlı değil");
    poll.mockResolvedValue({ status: "pending" });
    const cancel = vi.spyOn(authProviderClient, "cancel").mockResolvedValue(undefined);
    await click("Yeniden dene"); await click("Vazgeç"); await advance(30_000);
    expect(poll).toHaveBeenCalledTimes(1);
    // A poll that was already in flight must not sign in after cancel.
    expect(cancel).toHaveBeenCalledExactlyOnceWith("github", "flow-fixture");
  });

  it("releases a flow whose start reply arrives after the screen is gone", async () => {
    let resolve!: (value: typeof flow) => void;
    vi.spyOn(authProviderClient, "start").mockReturnValue(new Promise((done) => { resolve = done; }));
    const cancel = vi.spyOn(authProviderClient, "cancel").mockResolvedValue(undefined);
    await render(); await click("GitHub");
    await act(async () => root.render(<div />));
    await act(async () => { resolve(flow); });
    expect(cancel).toHaveBeenCalledExactlyOnceWith("github", "flow-fixture");
  });

  it("still hands over a session Rust stored even if cancel lost the race", async () => {
    vi.spyOn(authProviderClient, "start").mockResolvedValue(flow);
    let resolve!: (value: { status: "signed_in" } & typeof session) => void;
    vi.spyOn(authProviderClient, "poll").mockReturnValue(new Promise((done) => { resolve = done; }));
    vi.spyOn(authProviderClient, "cancel").mockResolvedValue(undefined);
    const onProviderSession = vi.fn();
    await render({ onProviderSession }); await click("GitHub"); await advance(5_000);
    await click("Vazgeç");
    await act(async () => { resolve({ status: "signed_in", ...session }); });
    expect(onProviderSession).toHaveBeenCalledExactlyOnceWith(session);
  });

  it("first run asks for a username after GitHub verifies and creates the account through Rust", async () => {
    vi.spyOn(authProviderClient, "start").mockResolvedValue(flow);
    vi.spyOn(authProviderClient, "poll").mockResolvedValue({ status: "verified", suggested_username: "octo_cat" });
    const setup = vi.spyOn(authProviderClient, "setup").mockResolvedValue(session);
    const onProviderSession = vi.fn();
    await render({ setup: true, onProviderSession }); await click("GitHub");
    expect(authProviderClient.start).toHaveBeenCalledWith("github", "setup");
    await advance(5_000);
    const field = document.querySelector<HTMLInputElement>('[role="dialog"] input')!;
    expect(field.value).toBe("octo_cat");
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, " Ada ");
      field.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => { document.querySelector('[role="dialog"] form')!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); });
    expect(setup).toHaveBeenCalledExactlyOnceWith("github", "flow-fixture", "ada");
    expect(onProviderSession).toHaveBeenCalledExactlyOnceWith(session);
  });

  it("the expired screen offers GitHub only when linked and still signs in through the same flow", async () => {
    vi.spyOn(authProviderClient, "start").mockResolvedValue(flow);
    await render({ expiredUsername: "deneme", linkedProviders: ["github"] });
    await click("GitHub ile devam et");
    expect(authProviderClient.start).toHaveBeenCalledWith("github", "login");
  });
});
it("opens the reset popover and copies a command using only a validated username", async () => {
  await render(); await input("username", " Demo "); await click("Parolanı mı unuttun?");
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain("apps/dashboard/backend");
  await click("Komutu kopyala"); expect(copy).toHaveBeenCalledExactlyOnceWith("npm run auth:reset-password -- demo");
});
it("never interpolates shell metacharacters into the recovery command", async () => {
  await render(); await input("username", "$(unsafe)"); await click("Parolanı mı unuttun?");
  await click("Komutu kopyala"); expect(copy).toHaveBeenCalledExactlyOnceWith("npm run auth:reset-password -- <kullanıcı>");
});
it("renders connecting", async () => {
  await act(async () => root.render(<AuthConnectionScreen />));
  expect(host.textContent).toContain("Amadeus başlatılıyor…"); expect(host.textContent).toContain("Arka plan servisleri hazırlanıyor.");
  expect(host.querySelector('[data-slot="spinner"]')).not.toBeNull();
});
it("renders offline, retries, and copies a fixed non-secret diagnostic", async () => {
  await act(async () => root.render(<AuthConnectionScreen offline onRetry={check} />));
  expect(host.querySelector("h1")?.textContent).toBe("Amadeus'a bağlanılamadı");
  await click("Yeniden dene"); expect(check).toHaveBeenCalledOnce();
  await click("Ayrıntıları kopyala"); expect(copy).toHaveBeenCalledExactlyOnceWith("Amadeus: arka plan servislerine bağlanılamadı. Hesap durumu doğrulanamadı.");
});

it("uses the locked username even when its DOM value is changed", async () => {
  await render({ expiredUsername: "demo" }); await input("username", "other"); await input("password", passphrase);
  await click("Giriş yap"); expect(submit).toHaveBeenCalledExactlyOnceWith("demo", passphrase);
});
it("toggles password visibility without submitting and hides it after submit", async () => {
  await render(); await input("username", "demo"); await input("password", passphrase);
  const toggle = host.querySelector<HTMLButtonElement>('[aria-label="Parolayı göster"]')!;
  await act(async () => toggle.click()); expect(host.querySelector<HTMLInputElement>('input[name="password"]')?.type).toBe("text");
  expect(submit).not.toHaveBeenCalled(); await click("Giriş yap");
  expect(host.querySelector<HTMLInputElement>('input[name="password"]')?.type).toBe("password");
});
it("keeps a failed clipboard write recoverable without showing raw errors", async () => {
  copy.mockRejectedValue(new Error("private clipboard diagnostic"));
  await act(async () => root.render(<AuthConnectionScreen offline onRetry={check} />));
  await click("Ayrıntıları kopyala"); expect(host.textContent).toContain("Kopyalanamadı.");
  expect(host.textContent).not.toContain("private clipboard diagnostic");
});
