import type { StreamEvent } from "@/lib/transcript";

const mocks = vi.hoisted(() => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));

const notice = (fields: Partial<StreamEvent> = {}): StreamEvent =>
  ({ type: "user_notice", id: "ntc_1", title: "Derleme", message: "Testler geçti", at: "2026-12-09T10:05:00Z", ...fields });
let alerts: typeof import("@/lib/agent-notice-alerts");
let prefs: typeof import("@/lib/notification-preferences");
let focus: ReturnType<typeof vi.spyOn>;

async function load() {
  vi.resetModules();
  alerts = await import("@/lib/agent-notice-alerts");
  prefs = await import("@/lib/notification-preferences");
}
const sent = () => mocks.invoke.mock.calls.map(([command, args]) => ({ command, ...args as object }));

describe("agent notice notifications (H7.3a-2)", () => {
  beforeEach(async () => {
    window.localStorage.clear();
    mocks.invoke.mockReset().mockResolvedValue(undefined);
    Object.defineProperty(window, "__TAURI_INTERNALS__", { value: {}, configurable: true });
    focus = vi.spyOn(document, "hasFocus").mockReturnValue(false);
    vi.spyOn(console, "warn").mockImplementation(() => {});
    await load();
  });
  afterEach(() => { Reflect.deleteProperty(window, "__TAURI_INTERNALS__"); vi.restoreAllMocks(); });

  it("sends the chat's name and the notice's text while the window is not in front", () => {
    alerts.alertAgentNotice(notice(), "Paketleme");
    expect(sent()).toEqual([{ command: "notify_agent_notice", id: "ntc_1", title: "Paketleme", message: "Testler geçti" }]);
  });

  // Two windows can both find the id unclaimed in storage. Each then asks the main process, which decides by the id
  // (desktop.rs); a window that came second is told so, and that is not a failure.
  it("gives the main process the notice's id, and takes its 'already shown' quietly", async () => {
    mocks.invoke.mockResolvedValueOnce(true).mockResolvedValueOnce(false);
    alerts.alertAgentNotice(notice(), "Sohbet");
    window.localStorage.clear();
    await load();
    alerts.alertAgentNotice(notice(), "Sohbet");
    await new Promise((resolve) => setTimeout(resolve));
    expect(sent().map((call) => (call as { id?: string }).id)).toEqual(["ntc_1", "ntc_1"]);
    expect(console.warn).not.toHaveBeenCalled();
  });

  it("the ids in memory are bounded like the stored ones, oldest out first", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
    const limit = alerts.REMEMBERED_NOTICE_LIMIT;
    for (let index = 0; index <= limit; index += 1) alerts.alertAgentNotice(notice({ id: `ntc_${index}` }), "Sohbet");
    expect(sent()).toHaveLength(limit + 1);
    // Still remembered: the newest `limit` ids.
    alerts.alertAgentNotice(notice({ id: "ntc_1" }), "Sohbet");
    alerts.alertAgentNotice(notice({ id: `ntc_${limit}` }), "Sohbet");
    expect(sent()).toHaveLength(limit + 1);
    // Let go: the oldest one.
    alerts.alertAgentNotice(notice({ id: "ntc_0" }), "Sohbet");
    expect(sent()).toHaveLength(limit + 2);
  });

  it.each([
    ["bidi override", "fatura\u{202E}gpj.exe", "faturagpj.exe"],
    ["bidi isolates", "\u{2066}a\u{2067}b\u{2068}c\u{2069}", "abc"],
    ["marks and zero width", "\u{200E}\u{200F}a\u{200B}b\u{200C}c\u{2060}d\u{FEFF}\u{AD}", "abcd"],
    ["control characters", "a\u0000b\u001B[31mc\u007F\u0085d", "a b [31mc d"],
    ["plain Turkish and emoji", "Ğüşıöç İ 🚀", "Ğüşıöç İ 🚀"],
  ])("a chat's name and the text lose invisible characters: %s", (_name, raw, clean) => {
    alerts.alertAgentNotice(notice({ message: raw }), raw);
    expect(sent()).toMatchObject([{ title: clean, message: clean }]);
  });

  it("a name of invisible characters only is Amadeus, and such a text is not sent", () => {
    alerts.alertAgentNotice(notice(), "\u{202E}\u{200B}\u{7} \u{2069}");
    expect(sent()).toMatchObject([{ title: "Amadeus" }]);
    alerts.alertAgentNotice(notice({ id: "ntc_2", message: "\u{202E}\u{200B}" }), "Sohbet");
    expect(sent()).toHaveLength(1);
  });

  it.each([undefined, null, "", "  \n "])("is titled Amadeus for a chat without a name (%j)", (title) => {
    alerts.alertAgentNotice(notice(), title);
    expect(sent()).toMatchObject([{ title: "Amadeus" }]);
  });

  it("is quiet while the window is in front, and for that notice also afterwards", () => {
    focus.mockReturnValue(true);
    alerts.alertAgentNotice(notice(), "Sohbet");
    focus.mockReturnValue(false);
    alerts.alertAgentNotice(notice(), "Sohbet");
    expect(sent()).toEqual([]);
  });

  it("sends one id once, also after the app reloads, and stores ids only", async () => {
    alerts.alertAgentNotice(notice(), "Sohbet");
    alerts.alertAgentNotice(notice({ message: "başka metin" }), "Sohbet");
    await load();
    alerts.alertAgentNotice(notice(), "Sohbet");
    expect(sent()).toHaveLength(1);
    expect(JSON.parse(window.localStorage.getItem(alerts.AGENT_NOTICE_STORAGE_KEY)!)).toEqual(["ntc_1"]);
    alerts.alertAgentNotice(notice({ id: "ntc_2" }), "Sohbet");
    expect(sent()).toHaveLength(2);
  });

  it("keeps a bounded number of ids, the newest", () => {
    for (let index = 0; index < alerts.REMEMBERED_NOTICE_LIMIT + 5; index += 1) alerts.alertAgentNotice(notice({ id: `ntc_${index}` }), "Sohbet");
    const ids = JSON.parse(window.localStorage.getItem(alerts.AGENT_NOTICE_STORAGE_KEY)!) as string[];
    expect(ids).toHaveLength(alerts.REMEMBERED_NOTICE_LIMIT);
    expect(ids.at(-1)).toBe(`ntc_${alerts.REMEMBERED_NOTICE_LIMIT + 4}`);
  });

  it("sends nothing while the preference is off; the sub-agent preference does not matter", () => {
    prefs.updateNotificationPreferences({ agentNotice: false });
    alerts.alertAgentNotice(notice(), "Sohbet");
    expect(sent()).toEqual([]);
    prefs.updateNotificationPreferences({ agentNotice: true, subagentApproval: false });
    alerts.alertAgentNotice(notice({ id: "ntc_2" }), "Sohbet");
    expect(sent()).toHaveLength(1);
  });

  it("ignores other events and a notice without an id or a text", () => {
    alerts.alertAgentNotice({ type: "text", delta: "x" }, "Sohbet");
    alerts.alertAgentNotice(notice({ id: undefined }), "Sohbet");
    alerts.alertAgentNotice(notice({ message: "  " }), "Sohbet");
    alerts.alertAgentNotice({ ...notice(), message: { a: 1 } } as unknown as StreamEvent, "Sohbet");
    expect(sent()).toEqual([]);
  });

  it("shortens an oversized name or text, and puts both on one line", () => {
    alerts.alertAgentNotice(notice({ message: `bir\n${"ğ".repeat(5_000)}` }), `ad\n${"ş".repeat(5_000)}`);
    const { title, message } = sent()[0] as unknown as { title: string; message: string };
    expect([...title].length).toBeLessThanOrEqual(80);
    expect([...message].length).toBeLessThanOrEqual(400);
    expect(title.startsWith("ad ş")).toBe(true);
    expect(message.startsWith("bir ğ")).toBe(true);
  });

  it("a failed or unstorable delivery does not throw and is not sent again", async () => {
    mocks.invoke.mockRejectedValue(new Error("desktop unavailable"));
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
    alerts.alertAgentNotice(notice(), "Sohbet");
    await Promise.resolve();
    alerts.alertAgentNotice(notice(), "Sohbet");
    expect(sent()).toHaveLength(1);
  });

  // H7.3c-2: files handed to the person go the same way, with a fixed text: a file's name and the caption stay in the chat.
  const file = (fields: object = {}): StreamEvent => ({ type: "user_file", id: "fil_1", caption: "gizli not", at: "2026-12-10T10:05:00Z",
    files: [{ attachment_id: "a1", name: "gizli-ad.pdf", mime: "application/pdf", size: 5 }], ...fields });

  it("announces files handed to the person with a fixed text, once, under the same preference", async () => {
    alerts.alertAgentNotice(file(), "Paketleme");
    alerts.alertAgentNotice(file(), "Paketleme");
    await load();
    alerts.alertAgentNotice(file(), "Paketleme");
    expect(sent()).toEqual([{ command: "notify_agent_notice", id: "fil_1", title: "Paketleme", message: "Bir dosya gönderildi" }]);
    prefs.updateNotificationPreferences({ agentNotice: false });
    alerts.alertAgentNotice(file({ id: "fil_2" }), "Paketleme");
    prefs.updateNotificationPreferences({ agentNotice: true });
    focus.mockReturnValue(true);
    alerts.alertAgentNotice(file({ id: "fil_3" }), "Paketleme");
    focus.mockReturnValue(false);
    alerts.alertAgentNotice(file({ id: "fil_3" }), "Paketleme");
    expect(sent()).toHaveLength(1);
  });

  it("does not announce files the chat does not show: none readable, or no id", () => {
    for (const fields of [{ files: [] }, { files: undefined }, { files: "x" }, { files: [{ name: "a" }] }, { id: undefined }, { id: 5 }]) {
      alerts.alertAgentNotice(file(fields), "Sohbet");
    }
    expect(sent()).toEqual([]);
  });

  // H7.3d-2: and a page the model shows, without its title.
  it("announces a page with a fixed text, once, under the same preference; not one the chat does not show", () => {
    const page = (fields: object = {}): StreamEvent => ({ type: "user_artifact", id: "uar_1", artifact_id: "art_0123456789abcdef", version: 1,
      title: "gizli başlık", attachment_id: "a".repeat(32), size: 5, at: "2026-12-10T10:05:00Z", ...fields });
    alerts.alertAgentNotice(page(), "Paketleme");
    alerts.alertAgentNotice(page(), "Paketleme");
    expect(sent()).toEqual([{ command: "notify_agent_notice", id: "uar_1", title: "Paketleme", message: "Bir sayfa hazırlandı" }]);
    for (const fields of [{ id: undefined }, { artifact_id: "x" }, { version: 0 }, { attachment_id: "a1" }, { size: 0 }, { title: "" }]) {
      alerts.alertAgentNotice(page({ id: "uar_2", ...fields }), "Paketleme");
    }
    prefs.updateNotificationPreferences({ agentNotice: false });
    alerts.alertAgentNotice(page({ id: "uar_3" }), "Paketleme");
    prefs.updateNotificationPreferences({ agentNotice: true });
    focus.mockReturnValue(true);
    alerts.alertAgentNotice(page({ id: "uar_4" }), "Paketleme");
    expect(sent()).toHaveLength(1);
  });

  it("does nothing in a browser preview", () => {
    Reflect.deleteProperty(window, "__TAURI_INTERNALS__");
    alerts.alertAgentNotice(notice(), "Sohbet");
    expect(sent()).toEqual([]);
  });
});
