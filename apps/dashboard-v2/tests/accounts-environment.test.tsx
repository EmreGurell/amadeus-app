import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsAccounts } from "@/components/app/settings-accounts";

const mocks = vi.hoisted(() => ({ json: vi.fn(), signedIn: true }));
vi.mock("@/lib/api", async () => ({ ...await vi.importActual<typeof import("@/lib/api")>("@/lib/api"), apiJson: mocks.json }));
vi.mock("@/lib/connection-client", async () => ({
  ...await vi.importActual<typeof import("@/lib/connection-client")>("@/lib/connection-client"),
  useServers: () => ({ list: { default_env: "local", servers: [{ id: "remote", name: "Test sunucu", signed_in: mocks.signedIn }] }, error: false }),
}));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => async () => true }));
vi.mock("@/components/app/settings-cli-updates", () => ({ CliUpdatesSection: () => <div data-cli-updates="" /> }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

const providers = [
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
  { id: "ollama", label: "Ollama", unit: "", kind: "local", logo_id: "ollama" },
];
const SECRET = "test-code-123";

let root: Root, host: HTMLDivElement;
let jobs: Array<Record<string, unknown>>;
let codeAnswer: () => Promise<unknown>;

// Calls as [service, method, path, body, target].
const calls = () => mocks.json.mock.calls.map((call) => ({ service: call[0], method: call[1], path: call[2], body: call[3], target: call[6] as string | undefined }));
const callsTo = (path: string, method?: string) => calls().filter((call) => call.path === path && (method === undefined || call.method === method));

async function settle() { await act(async () => { await vi.advanceTimersByTimeAsync(0); }); }
async function render() { await act(async () => root.render(<SettingsAccounts />)); await settle(); }
async function chooseEnvironment(env: string) {
  const select = host.querySelector('select[aria-label="Hesap ortamı"]') as HTMLSelectElement;
  await act(async () => { select.value = env; select.dispatchEvent(new Event("change", { bubbles: true })); });
  await settle();
}
async function click(text: string) {
  const button = Array.from(host.querySelectorAll("button")).find((item) => item.textContent?.includes(text))!;
  await act(async () => button.click());
  await settle();
}
async function type(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
const codeField = () => host.querySelector<HTMLInputElement>("#login-code");

beforeEach(() => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers();
  jobs = [];
  mocks.signedIn = true;
  codeAnswer = async () => ({ session_id: "s1", status: "running", auth_url: "https://login.example.test/x", needs_code: false });
  mocks.json.mockReset().mockImplementation(async (_service: string, method: string, path: string) => {
    if (path === "/accounts/providers") return { providers };
    if (path === "/accounts" && method === "GET") return [];
    if (path === "/accounts/login" && method === "POST") return { session_id: "s1", status: "running", auth_url: "https://login.example.test/x", ...jobs.shift() };
    if (path === "/accounts/login/s1" && method === "GET") return { session_id: "s1", status: "running", auth_url: "https://login.example.test/x", ...jobs.shift() };
    if (path === "/accounts/login/s1/code") return codeAnswer();
    if (path === "/accounts/login/s1/cancel") return { session_id: "s1", status: "cancelled" };
    if (path === "/api/tags") return { models: [] };
    return {};
  });
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(async () => {
  // The login lives outside the page: end it so the next test starts clean.
  const cancel = Array.from(host.querySelectorAll("button")).find((item) => item.textContent === "İptal");
  if (cancel) { await act(async () => cancel.click()); await settle(); }
  await act(async () => root.unmount());
  host.remove();
  vi.useRealTimers();
});

describe("accounts environment", () => {
  it("shows the select and sends nothing to a server while this computer is chosen", async () => {
    await render();
    expect(host.querySelector('select[aria-label="Hesap ortamı"]')).not.toBeNull();
    expect(callsTo("/accounts", "GET").every((call) => call.target === undefined)).toBe(true);
    expect(callsTo("/accounts/providers").every((call) => call.target === undefined)).toBe(true);
    expect(mocks.json.mock.calls.some((call) => call[0] === "ollama")).toBe(true);
    expect(host.querySelector("[data-cli-updates]")).not.toBeNull();
  });

  it("sends everything to the chosen server and hides what is only about this computer", async () => {
    await render();
    mocks.json.mockClear();
    await chooseEnvironment("remote");
    expect(callsTo("/accounts", "GET").length).toBeGreaterThan(0);
    expect(callsTo("/accounts", "GET").every((call) => call.target === "remote")).toBe(true);
    expect(callsTo("/accounts/providers").every((call) => call.target === "remote")).toBe(true);
    expect(mocks.json.mock.calls.some((call) => call[0] === "ollama")).toBe(false);
    expect(host.querySelector("[data-cli-updates]")).toBeNull();
    expect(host.textContent).not.toContain("Model ekle");
  });

  it("shows a message and sends nothing once the chosen server is signed out", async () => {
    await render();
    await chooseEnvironment("remote");
    mocks.signedIn = false;
    await render();
    expect(host.textContent).toContain("Bu sunucu kayıtlı değil ya da girişi kapalı");
    expect(host.querySelector("[data-cli-updates]")).toBeNull();
    mocks.json.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(11_000); });
    expect(mocks.json).not.toHaveBeenCalled();
  });
});

describe("login pinned to its environment", () => {
  it("polls, shows its panel and ends on the server it was started on, whatever the select says", async () => {
    await render();
    await chooseEnvironment("remote");
    await click("Bağlan");
    const start = callsTo("/accounts/login", "POST");
    expect(start).toHaveLength(1);
    expect(start[0].target).toBe("remote");
    expect(host.textContent).toContain("Tarayıcıda aç");

    await chooseEnvironment("local");
    expect(host.textContent).not.toContain("Tarayıcıda aç");
    expect(host.textContent).toContain("Başka bir ortamda giriş sürüyor");
    mocks.json.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(2_100); });
    const polls = callsTo("/accounts/login/s1", "GET");
    expect(polls.length).toBeGreaterThan(0);
    expect(polls.every((call) => call.target === "remote")).toBe(true);

    await chooseEnvironment("remote");
    expect(host.textContent).toContain("Tarayıcıda aç");
    await click("İptal");
    const cancel = callsTo("/accounts/login/s1/cancel", "POST");
    expect(cancel).toHaveLength(1);
    expect(cancel[0].target).toBe("remote");
  });

  it("finalizes on the login's own server after the page was left", async () => {
    await render();
    await chooseEnvironment("remote");
    await click("Bağlan");
    await act(async () => root.unmount());
    root = createRoot(host);
    jobs.push({ status: "done" });
    mocks.json.mockClear();
    await act(async () => { await vi.advanceTimersByTimeAsync(2_100); });
    const finalize = callsTo("/accounts/login/s1/finalize", "POST");
    expect(finalize).toHaveLength(1);
    expect(finalize[0].target).toBe("remote");
  });
});

describe("pasted login code", () => {
  async function startWithCode() {
    jobs.push({ needs_code: true });
    await render();
    await chooseEnvironment("remote");
    await click("Bağlan");
  }

  it("shows a labelled field under the button only when the job asks for a code", async () => {
    await startWithCode();
    expect(host.textContent).toContain("Giriş kodu");
    expect(host.textContent).toContain("Kod göstermiyorsa bir şey yapma");
    expect(codeField()).not.toBeNull();
    expect(host.querySelector<HTMLButtonElement>('form button[type="submit"]')!.disabled).toBe(true);
  });

  it("shows nothing new for an older server that does not send needs_code", async () => {
    await render();
    await chooseEnvironment("remote");
    await click("Bağlan");
    expect(host.textContent).toContain("Tarayıcıda aç");
    expect(codeField()).toBeNull();
  });

  it("sends the trimmed code to the login's environment, clears the field and applies the answer", async () => {
    await startWithCode();
    await type(codeField()!, `  ${SECRET} \n`);
    await click("Gönder");
    const sent = callsTo("/accounts/login/s1/code", "POST");
    expect(sent).toHaveLength(1);
    expect(sent[0].body).toEqual({ code: SECRET });
    expect(sent[0].target).toBe("remote");
    // The answer says the CLI no longer waits: the field goes away.
    expect(codeField()).toBeNull();
  });

  it("keeps the field, clears nothing and shows the error when sending fails, then lets the person try again", async () => {
    await startWithCode();
    const { ApiError } = await import("@/lib/api");
    codeAnswer = async () => { throw new ApiError(400, JSON.stringify({ message: "Kod yanlış" })); };
    await type(codeField()!, SECRET);
    await click("Gönder");
    expect(host.querySelector('form [role="alert"]')?.textContent).toBe("Kod yanlış");
    expect(codeField()!.value).toBe(SECRET);
    codeAnswer = async () => ({ session_id: "s1", status: "running", auth_url: "https://login.example.test/x", needs_code: true });
    await click("Gönder");
    expect(host.querySelector('form [role="alert"]')).toBeNull();
    expect(callsTo("/accounts/login/s1/code")).toHaveLength(2);
    // Still waiting for a code: the field is empty and ready again.
    expect(codeField()!.value).toBe("");
  });

  it("never writes the code to the console", async () => {
    const spies = (["log", "info", "warn", "error", "debug"] as const).map((name) => vi.spyOn(console, name).mockImplementation(() => {}));
    await startWithCode();
    await type(codeField()!, SECRET);
    await click("Gönder");
    for (const spy of spies) expect(JSON.stringify(spy.mock.calls)).not.toContain(SECRET);
    spies.forEach((spy) => spy.mockRestore());
  });
});
