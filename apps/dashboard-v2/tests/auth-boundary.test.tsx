import { StrictMode, act, useEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { AuthBoundary, START_LIMIT_MS } from "@/components/app/auth-boundary";
import { SettingsAccount } from "@/components/app/settings-account";
import { Input } from "@/components/ui/input";
import { Dialog, DialogContent, DialogTitle, DialogDescription } from "@/components/ui/dialog";
import { useAttachments } from "@/hooks/use-attachments";
import { AttachmentPreviewDialog } from "@/components/app/attachment-preview";
import { DropdownMenu, DropdownMenuTrigger, DropdownMenuContent, DropdownMenuItem } from "@/components/ui/dropdown-menu";
import { authProviderClient } from "@/lib/auth-provider-client";

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), listen: vi.fn(), uploadAttachment: vi.fn(), deleteAttachment: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
const emitted = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));
vi.mock("@tauri-apps/api/event", () => ({ listen: mocks.listen, emit: emitted }));
vi.mock("@/lib/attachment-api", () => ({
  uploadAttachment: mocks.uploadAttachment, deleteAttachment: mocks.deleteAttachment,
  attachmentPreviewUrl: () => "amadeus-attachment://localhost/test-attachment",
}));
vi.mock("@/lib/api", () => ({ apiJson: vi.fn() }));
const testPassphrase = "test-only-passphrase";
const user = { kind: "user", id: "test-user", name: "deneme" };
const reply = { user: { id: user.id, username: user.name }, expires_at: "2026-11-15T00:00:00Z" };
const mounted = vi.fn(), cleaned = vi.fn();
const attachment = { id: "test-attachment", name: "draft.txt", kind: "text" as const, mime: "text/plain", size: 5 };
const referencedIds = () => new Set<string>();
function Workspace() {
  const [text, setText] = useState("");
  const [open, setOpen] = useState(false);
  const attachments = useAttachments("test-draft", referencedIds);
  useEffect(() => { mounted(); return () => { cleaned(); }; }, []);
  return <div data-workspace>
    <Input aria-label="Taslak" value={text} onChange={(event) => setText(event.target.value)} />
    <button onClick={() => { void attachments.addFiles([new File(["draft"], "draft.txt", { type: "text/plain" })]); }}>Ek ekle</button>
    {attachments.items.map((item) => <span key={item.id} data-attachment data-status={item.status}>{item.fileName}</span>)}
    <button onClick={() => setOpen(true)}>Dialog aç</button>
    <Dialog open={open} onOpenChange={setOpen}><DialogContent>
      <DialogTitle>Örnek dialog</DialogTitle><DialogDescription>Test açıklaması</DialogDescription>
    </DialogContent></Dialog>
    <SettingsAccount />
  </div>;
}
let root: Root, container: HTMLDivElement;
let handlers: Map<string, Set<() => void>>, stops: ReturnType<typeof vi.fn>[];
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((yes) => { resolve = yes; });
  return { promise, resolve };
}
async function render(strict = false) {
  const app = <AuthBoundary><Workspace /></AuthBoundary>;
  await act(async () => { root.render(strict ? <StrictMode>{app}</StrictMode> : app); });
}
async function event(name: string) { await act(async () => { handlers.get(name)?.forEach((handler) => handler()); }); }
async function input(name: string, value: string) {
  const field = document.querySelector<HTMLInputElement>(`input[name="${name}"], input[aria-label="${name}"]`)!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
async function submit() { await act(async () => { document.querySelector("form")!.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true })); }); }
async function click(text: string) {
  const button = Array.from(document.querySelectorAll("button")).find((item) => item.textContent === text)!;
  await act(async () => { button.click(); });
}
async function credentials(setup = false) {
  await input("username", "Deneme"); await input("password", testPassphrase);
  if (setup) await input("password-repeat", testPassphrase);
}
beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true; handlers = new Map(); stops = [];
  mocks.listen.mockReset().mockImplementation(async (name: string, callback: () => void) => {
    const group = handlers.get(name) ?? new Set(); handlers.set(name, group); group.add(callback);
    const stop = vi.fn(() => group.delete(callback)); stops.push(stop); return stop;
  });
  mocks.invoke.mockReset().mockResolvedValue({ setup_required: false, user: null });
  mocks.uploadAttachment.mockReset().mockResolvedValue(attachment);
  mocks.deleteAttachment.mockReset().mockResolvedValue(undefined);
  mounted.mockClear(); cleaned.mockClear(); localStorage.clear(); sessionStorage.clear();
  // Settings > Hesap reads the account separately; keep it out of the invoke queue.
  vi.spyOn(authProviderClient, "options").mockResolvedValue({ google: true, github: true });
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ id: user.id, username: user.name, has_password: true, providers: [] });
  vi.spyOn(authProviderClient, "googleStatus").mockResolvedValue({ client: true, backend: true });
  container = document.createElement("div"); document.body.appendChild(container); root = createRoot(container);
});
afterEach(async () => { await act(async () => { root.unmount(); }); document.body.innerHTML = ""; vi.restoreAllMocks(); });

it("checks Rust before mounting protected screens and restores a saved session", async () => {
  const pending = deferred<{ setup_required: boolean; user: typeof user }>(); mocks.invoke.mockReturnValue(pending.promise);
  await render();
  expect(document.querySelector('[role="status"]')?.textContent).toContain("Amadeus başlatılıyor");
  expect(mounted).not.toHaveBeenCalled(); expect(mocks.invoke).toHaveBeenCalledExactlyOnceWith("auth_status");
  await act(async () => pending.resolve({ setup_required: false, user }));
  expect(mounted).toHaveBeenCalledOnce(); expect(document.body.textContent).toContain("Hesap");
  expect(document.body.textContent).toContain(user.name); expect(document.querySelector("form")).toBeNull();
});
it("validates setup rules and matching passwords, then sends only the exact setup contract", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: true, user: null }).mockResolvedValue(reply);
  await render(); expect(document.querySelector("h1")?.textContent).toBe("Amadeus'a hoş geldin");
  expect(document.body.textContent).toContain("En az 12 karakter");
  await input("username", "x"); await submit(); expect(document.querySelector('[role="alert"]')?.textContent).toContain("2–32");
  await input("username", "deneme"); await input("password", "short"); await submit();
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("en az 12");
  await credentials(); await input("password-repeat", "another-test-value"); await submit();
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Parolalar eşleşmiyor."); expect(mocks.invoke).toHaveBeenCalledTimes(1);
  await input("password-repeat", testPassphrase); await submit();
  expect(mocks.invoke).toHaveBeenLastCalledWith("auth_setup", { username: "deneme", password: testPassphrase });
  expect(mounted).toHaveBeenCalledOnce(); expect(localStorage.length).toBe(0); expect(sessionStorage.length).toBe(0);
});
it("logs in through Rust, blocks duplicate submits, and uses password autocomplete", async () => {
  const pending = deferred<typeof reply>();
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user: null }).mockReturnValue(pending.promise);
  await render(); const field = document.querySelector<HTMLInputElement>('input[name="password"]')!;
  expect(field.type).toBe("password"); expect(field.autocomplete).toBe("current-password");
  expect(document.querySelector('input[name="password-repeat"]')).toBeNull();
  await credentials(); await submit(); await submit(); expect(mocks.invoke).toHaveBeenCalledTimes(2); expect(field.disabled).toBe(true);
  expect(mocks.invoke).toHaveBeenLastCalledWith("auth_login", { username: "deneme", password: testPassphrase });
  await act(async () => pending.resolve(reply)); expect(document.querySelector("form")).toBeNull();
});
it.each([false, true])("accepts a successful submit despite expiry from another window (setup: %s)", async (setup) => {
  const pending = deferred<typeof reply>();
  mocks.invoke.mockResolvedValueOnce({ setup_required: setup, user: null }).mockReturnValue(pending.promise);
  await render(); await credentials(setup); await submit();
  await event("backend-session-expired");
  expect(document.querySelector<HTMLInputElement>('input[name="password"]')?.disabled).toBe(true);
  await submit(); expect(mocks.invoke).toHaveBeenCalledTimes(2);
  await act(async () => pending.resolve(reply));
  expect(document.querySelector("form")).toBeNull(); expect(mounted).toHaveBeenCalledOnce();
  await event("backend-session-expired");
  expect(document.querySelector("h1")?.textContent).toBe("Oturumun sona erdi");
});
it("offers a session re-check on the expired screen after a partly failed re-login", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user })
    .mockRejectedValueOnce("private diagnostic").mockResolvedValue({ setup_required: false, user });
  await render(); await event("backend-session-expired");
  expect(document.querySelector("h1")?.textContent).toBe("Oturumun sona erdi");
  await credentials(); await submit();
  expect(document.body.textContent).not.toContain("Kullanıcı adı ya da parola hatalı.");
  await click("Oturumu yeniden kontrol et");
  expect(document.querySelector("form")).toBeNull(); expect(mounted).toHaveBeenCalledOnce();
});
it("remembers linked providers after login so the expired screen offers GitHub", async () => {
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ id: user.id, username: user.name, has_password: false, providers: [{ provider: "github", handle: null }] });
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user: null }).mockResolvedValue(reply);
  await render(); await credentials(); await submit();
  expect(document.querySelector("form")).toBeNull();
  await event("backend-session-expired");
  expect(document.querySelector("h1")?.textContent).toBe("Oturumun sona erdi");
  expect(document.body.textContent).toContain("GitHub ile devam et");
});
it("local backend: no login screen, and an expired session renews silently with the workspace kept on screen", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user, local: true })
    .mockResolvedValueOnce({ setup_required: false, user, local: true });
  await render();
  expect(mounted).toHaveBeenCalledOnce(); expect(document.querySelector("form")).toBeNull();
  await input("Taslak", "yarım kalan taslak");
  await event("backend-session-expired");
  expect(document.querySelector("h1")?.textContent ?? "").not.toBe("Oturumun sona erdi");
  expect(document.body.textContent).not.toContain("Amadeus başlatılıyor");
  expect(mocks.invoke).toHaveBeenLastCalledWith("auth_status");
  expect(document.querySelector<HTMLInputElement>('input[aria-label="Taslak"]')?.value).toBe("yarım kalan taslak");
  expect(mounted).toHaveBeenCalledOnce(); expect(cleaned).not.toHaveBeenCalled();
  expect(document.body.textContent).not.toContain("Çıkış yap"); expect(document.body.textContent).toContain("Adı değiştir");
  expect(emitted).toHaveBeenLastCalledWith("desktop-auth-changed", { authenticated: true, reset: false });
});
it("local backend: a failed silent renewal shows the connection error, not a login form", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user, local: true }).mockRejectedValueOnce("offline");
  await render(); await event("backend-session-expired");
  expect(document.body.textContent).toContain("Amadeus'a bağlanılamadı"); expect(document.querySelector('input[name="password"]')).toBeNull();
});
it("keeps attachments through a session lock and deletes them on real unmount", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await render(); await click("Ek ekle");
  expect(document.querySelector("[data-attachment]")?.textContent).toBe("draft.txt");
  expect(document.querySelector("[data-attachment]")?.getAttribute("data-status")).toBe("ready");
  await event("backend-session-expired");
  expect(mocks.deleteAttachment).not.toHaveBeenCalled();
  await credentials(); await submit();
  expect(document.querySelector("[data-attachment]")?.textContent).toBe("draft.txt");
  expect(mocks.uploadAttachment).toHaveBeenCalledOnce(); expect(mocks.deleteAttachment).not.toHaveBeenCalled();
  await event("backend-session-expired");
  await act(async () => root.render(<div />));
  expect(mocks.deleteAttachment).toHaveBeenCalledExactlyOnceWith(attachment.id);
});
it("does not cancel an upload on lock and retains its completed attachment", async () => {
  const pending = deferred<typeof attachment>(); mocks.uploadAttachment.mockReturnValue(pending.promise);
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await render(); await click("Ek ekle");
  const signal = mocks.uploadAttachment.mock.calls[0][2].signal as AbortSignal;
  await event("backend-session-expired"); expect(signal.aborted).toBe(false);
  await act(async () => pending.resolve(attachment));
  await credentials(); await submit();
  expect(document.querySelector("[data-attachment]")?.getAttribute("data-status")).toBe("ready");
  expect(mocks.deleteAttachment).not.toHaveBeenCalled();
});
it("still cancels a pending upload when the locked workspace really unmounts", async () => {
  const pending = deferred<typeof attachment>(); mocks.uploadAttachment.mockReturnValue(pending.promise);
  mocks.invoke.mockResolvedValue({ setup_required: false, user });
  await render(); await click("Ek ekle");
  const signal = mocks.uploadAttachment.mock.calls[0][2].signal as AbortSignal;
  await event("backend-session-expired");
  await act(async () => root.render(<div />)); expect(signal.aborted).toBe(true);
  await act(async () => pending.resolve(attachment));
  expect(mocks.deleteAttachment).toHaveBeenCalledExactlyOnceWith(attachment.id);
});
it("shows failed login feedback after a concurrent expiry and allows a retry", async () => {
  let reject!: (reason: string) => void;
  const pending = new Promise((_, no) => { reject = no; });
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user: null }).mockReturnValueOnce(pending).mockResolvedValue(reply);
  await render(); await credentials(); await submit(); await event("backend-session-expired");
  await act(async () => reject("Kimlik doğrulama işlemi başarısız (HTTP 401)"));
  expect(document.querySelector('[role="alert"]')?.textContent).toBe("Kullanıcı adı ya da parola hatalı.");
  expect(document.querySelector<HTMLInputElement>('input[name="password"]')?.disabled).toBe(false);
  expect(mounted).not.toHaveBeenCalled();
  await credentials(); await submit(); expect(mounted).toHaveBeenCalledOnce();
});
it("hides attachment preview portals and pauses their Escape handler during a lock", async () => {
  const close = vi.fn();
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await act(async () => root.render(<AuthBoundary>
    <AttachmentPreviewDialog item={{ ...attachment, kind: "image" }} onClose={close} />
  </AuthBoundary>));
  const shown = () => { const dialog = document.querySelector<HTMLElement>('[role="dialog"]'); return dialog !== null && dialog.closest('[style*="display: none"]') === null; };
  const escape = () => act(async () => { document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
  expect(shown()).toBe(true);
  await event("backend-session-expired"); expect(shown()).toBe(false);
  await escape();
  expect(close).not.toHaveBeenCalled();
  await credentials(); await submit(); expect(shown()).toBe(true);
  await escape();
  expect(close).toHaveBeenCalledOnce();
});
it("hides a portaled menu and releases its pointer lock for login", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await act(async () => root.render(<AuthBoundary>
    <DropdownMenu open><DropdownMenuTrigger>Menü</DropdownMenuTrigger>
      <DropdownMenuContent><DropdownMenuItem>Örnek işlem</DropdownMenuItem></DropdownMenuContent>
    </DropdownMenu>
  </AuthBoundary>));
  const menu = document.querySelector<HTMLElement>('[role="menu"]')!;
  await event("backend-session-expired"); expect(menu.closest('[style*="display: none"]')).not.toBeNull();
  expect(document.body.style.pointerEvents).not.toBe("none");
  expect(document.activeElement).toBe(document.querySelector('input[name="password"]'));
  await credentials(); await submit(); expect(menu.closest('[style*="display: none"]')).toBeNull();
});
it.each([["401", "Kullanıcı adı ya da parola hatalı.", "alert"], ["429", "Çok fazla giriş denemesi", "status"], ["500", "İşlem tamamlanamadı", "status"]])("shows Turkish login HTTP %s errors and clears passwords", async (status, message, role) => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user: null }).mockRejectedValue(`Kimlik doğrulama işlemi başarısız (HTTP ${status})`);
  await render(); await credentials(); await submit(); expect(document.querySelector(`form [role="${role}"]`)?.textContent).toContain(message);
  if (status !== "401") expect(document.body.textContent).not.toContain("Kullanıcı adı ya da parola hatalı.");
  expect(document.querySelector<HTMLInputElement>('input[name="password"]')?.value).toBe(""); expect(mounted).not.toHaveBeenCalled();
});
it.each([["403", "Uzaktan veya proxy üzerinden"], ["409", "Hesap zaten oluşturulmuş"]])("explains setup HTTP %s in Turkish", async (status, message) => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: true, user: null }).mockRejectedValue(`Kimlik doğrulama işlemi başarısız (HTTP ${status})`);
  await render(); await credentials(true); await submit(); expect(document.querySelector('form [role="status"]')?.textContent).toContain(message);
});
it("hides raw diagnostics and recovers a session saved before a provisioning error", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user: null }).mockRejectedValueOnce("private diagnostic").mockResolvedValue({ setup_required: false, user });
  await render(); await credentials(); await submit(); expect(document.body.textContent).not.toContain("private diagnostic");
  await click("Parolanı mı unuttun?"); await click("Oturumu yeniden kontrol et"); expect(document.querySelector("form")).toBeNull(); expect(mounted).toHaveBeenCalledOnce();
});
// The app gives its services this long to start before it calls it an error.
async function renderPastStart() {
  vi.useFakeTimers();
  try {
    await render();
    expect(document.body.textContent).toContain("Amadeus başlatılıyor…"); expect(document.querySelector('[role="alert"]')).toBeNull();
    await act(async () => { await vi.advanceTimersByTimeAsync(START_LIMIT_MS + 1000); });
  } finally { vi.useRealTimers(); }
}
it("retries unavailable startup and cleans old listeners", async () => {
  mocks.invoke.mockRejectedValue("private diagnostic");
  await renderPastStart(); mocks.invoke.mockReset().mockResolvedValue({ setup_required: false, user: null }); expect(document.querySelector('[role="alert"]')?.textContent).toContain("Arka plan servisleri yanıt vermiyor");
  expect(document.body.textContent).not.toContain("private diagnostic"); await click("Yeniden dene");
  expect(document.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap"); expect(stops.slice(0, 2).every((stop) => stop.mock.calls.length === 1)).toBe(true);
  expect(mocks.invoke).toHaveBeenCalledTimes(1); await event("backend-ready"); expect(mocks.invoke).toHaveBeenCalledTimes(1);
});
it("recovers startup when backend-ready arrives", async () => {
  mocks.invoke.mockRejectedValueOnce("unavailable").mockResolvedValue({ setup_required: true, user: null });
  await render(); expect(document.body.textContent).toContain("Amadeus başlatılıyor…"); await event("backend-ready"); expect(document.querySelector("h1")?.textContent).toBe("Amadeus'a hoş geldin");
});
it("preserves composer effects and text while hiding portaled dialogs and releasing focus on expiry", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await render(); await input("Taslak", "Gönderilmemiş mesaj"); await click("Dialog aç");
  const dialog = document.querySelector<HTMLElement>('[role="dialog"]')!;
  await event("backend-session-expired"); expect(document.querySelector("h1")?.textContent).toBe("Oturumun sona erdi");
  expect(document.body.textContent).toContain("Tekrar giriş yap; yazdığın taslak seni bekliyor.");
  expect(document.activeElement).toBe(document.querySelector('input[name="password"]'));
  const content = document.querySelector<HTMLElement>("[data-session-content]")!;
  expect(content.hidden).toBe(true); expect(content.hasAttribute("inert")).toBe(true);
  expect(content.style.display).toBe("none"); expect(dialog.style.display).toBe("none");
  expect(cleaned).not.toHaveBeenCalled(); await credentials(); await submit();
  expect(document.querySelector<HTMLInputElement>('[aria-label="Taslak"]')?.value).toBe("Gönderilmemiş mesaj");
  expect(mounted).toHaveBeenCalledOnce(); expect(cleaned).not.toHaveBeenCalled();
  expect(content.hidden).toBe(false); expect(content.hasAttribute("inert")).toBe(false);
  expect(content.style.display).toBe("contents"); expect(dialog.style.display).toBe("");
});
it("rejects a status response arriving after expiry", async () => {
  const pending = deferred<{ setup_required: boolean; user: typeof user }>(); mocks.invoke.mockReturnValue(pending.promise);
  await render(); await event("backend-session-expired"); await act(async () => pending.resolve({ setup_required: false, user }));
  expect(document.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap"); expect(mounted).not.toHaveBeenCalled();
});
it("discards the retained workspace when another account logs in", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue({ ...reply, user: { id: "second-user", username: "ikinci" } });
  await render(); await input("Taslak", "Önceki hesap"); await event("backend-session-expired"); await click("Başka hesapla giriş yap"); await credentials(); await submit();
  expect(document.querySelector<HTMLInputElement>('[aria-label="Taslak"]')?.value).toBe(""); expect(document.body.textContent).toContain("ikinci");
});
it.each([false, true])("logs out via Rust and discards drafts, including remote failure (%s)", async (fails) => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user });
  if (fails) mocks.invoke.mockRejectedValue("private diagnostic"); else mocks.invoke.mockResolvedValue(undefined);
  await render(); await input("Taslak", "Çıkışta sil"); await click("Çıkış yap"); expect(mocks.invoke).toHaveBeenLastCalledWith("auth_logout");
  expect(document.querySelector("[data-workspace]")).toBeNull(); expect(document.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap");
  expect(document.body.textContent).not.toContain("private diagnostic");
  expect(mocks.invoke.mock.calls.some(([command]) => command === "auth_login" || command === "auth_setup")).toBe(false);
  expect(document.body.textContent).not.toContain("Kullanıcı adı ya da parola hatalı.");
  expect(document.querySelector('input[name="password"]')?.getAttribute("aria-invalid")).toBe("false");
  if (fails) {
    expect(document.querySelector('[role="status"]')?.textContent).toBe("Çıkış işlemi tamamen doğrulanamadı. Sunucudaki oturum açık kalmış olabilir. Yeniden denemek için uygulamayı açıp hesabından çıkış yap.");
    expect(document.querySelector(".auth-error")).toBeNull();
  } else expect(document.querySelector(".auth-notice")).toBeNull();
});
it("cleans up listeners in StrictMode and on unmount", async () => {
  await render(true); expect([...handlers.values()].reduce((count, set) => count + set.size, 0)).toBe(2);
  await act(async () => root.render(<div />)); expect(stops.every((stop) => stop.mock.calls.length === 1)).toBe(true);
  expect([...handlers.values()].every((set) => set.size === 0)).toBe(true);
});
it("requires event subscriptions before login and retries failed subscriptions", async () => {
  mocks.listen.mockRejectedValueOnce("unavailable"); await render(); expect(mocks.invoke).not.toHaveBeenCalled();
  expect(document.querySelector('[role="alert"]')?.textContent).toContain("Arka plan servisleri yanıt vermiyor");
  await click("Yeniden dene"); expect(mocks.invoke).toHaveBeenCalledExactlyOnceWith("auth_status");
  expect(document.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap");
});

it("keeps setup visible when an unrelated window reports an expired session", async () => {
  mocks.invoke.mockResolvedValue({ setup_required: true, user: null });
  await render(); await event("backend-session-expired");
  expect(document.querySelector("h1")?.textContent).toBe("Amadeus'a hoş geldin");
});
it("keeps logout authoritative when concurrent requests report expired sessions", async () => {
  const pending = deferred<void>();
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockReturnValue(pending.promise);
  await render(); await click("Çıkış yap"); await event("backend-session-expired");
  expect(document.querySelector('[role="status"]')?.textContent).toContain("Amadeus başlatılıyor");
  await act(async () => pending.resolve());
  expect(document.querySelector("h1")?.textContent).toBe("Sunucuna giriş yap");
  expect(document.querySelector("[data-workspace]")).toBeNull();
});

it("discards retained drafts only when switching away from the expired account", async () => {
  mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(reply);
  await render(); await input("Taslak", "Korunan taslak"); await event("backend-session-expired");
  const username = document.querySelector<HTMLInputElement>('input[name="username"]')!;
  expect(username.readOnly).toBe(true); expect(username.value).toBe(user.name);
  expect(cleaned).not.toHaveBeenCalled(); await click("Başka hesapla giriş yap");
  expect(cleaned).toHaveBeenCalledOnce(); expect(document.querySelector("[data-workspace]")).toBeNull();
  expect(document.querySelector<HTMLInputElement>('input[name="username"]')?.readOnly).toBe(false);
  expect(document.querySelector<HTMLInputElement>('input[name="username"]')?.value).toBe("");
});
it("shows a linked provider on expiry using the remembered account", async () => {
  vi.spyOn(authProviderClient, "account").mockResolvedValue({ id: user.id, username: user.name, has_password: true, providers: [{ provider: "github", handle: null }] });
  mocks.invoke.mockResolvedValue({ setup_required: false, user: { ...user, linked_providers: ["github"] } });
  await render(); await event("backend-session-expired");
  expect(document.body.textContent).toContain("GitHub ile devam et");
  expect(document.body.textContent).not.toContain("Google ile devam et");
});

it("an unreachable backend offers a retry, with no way to switch servers", async () => {
  mocks.invoke.mockRejectedValue("Backend kimlik doğrulama bağlantısı kurulamadı");
  await renderPastStart();
  expect(document.querySelector("h1")?.textContent).toBe("Amadeus'a bağlanılamadı");
  expect(document.body.textContent).toContain("Arka plan servisleri yanıt vermiyor");
  expect(document.body.textContent).not.toContain("Bu bilgisayara dön");
});

it("resets native chat windows on explicit account discard, never on initial boot or same-account expiry", async () => {
  Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
  try {
    mocks.invoke.mockResolvedValueOnce({ setup_required: false, user }).mockResolvedValue(undefined);
    await render();
    expect(mocks.invoke.mock.calls.some(([command]) => command === "chat_window_reset")).toBe(false);
    await event("backend-session-expired");
    expect(mocks.invoke.mock.calls.some(([command]) => command === "chat_window_reset")).toBe(false);
    await click("Başka hesapla giriş yap");
    expect(mocks.invoke.mock.calls.filter(([command]) => command === "chat_window_reset")).toHaveLength(1);
  } finally {
    delete (window as unknown as Record<string, unknown>).__TAURI_INTERNALS__;
  }
});
