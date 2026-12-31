// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { GroupMessage } from "@/lib/api";
import { ARTIFACT_SANDBOX } from "@/lib/artifact-frame";

// H7.3e-2b: what a group participant hands to the person is a row of its own in the room's messages, drawn with the main
// chat's lines; while the window is not in front a new one is told with a fixed text.

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), post: vi.fn(), notify: vi.fn(), roomsChanged: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJson: mocks.post, apiJsonWithTimeout: mocks.request }));
vi.mock("@/lib/desktop-bridge", async (original) => ({ ...await original<object>(), notifyAgentNotice: mocks.notify }));
vi.mock("@/components/app/chat-screen", () => ({
  COMPOSER_CLASSES: {}, ContextBar: () => null,
  ComposerEffects: ({ children }: { children: ReactNode }) => <>{children}</>,
}));
vi.mock("@/components/app/dictation-footer", () => ({
  DictationFooter: ({ children }: { children: (microphone: ReactNode) => ReactNode }) => <>{children(null)}</>,
}));
vi.mock("@/components/app/confirm-dialog", () => ({ useConfirm: () => vi.fn() }));
vi.mock("@/hooks/use-gateway-agents", () => {
  const agents = [{ id: "coder", name: "Coder", brand: "codex", engine: null, disabled: false }];
  return { useGatewayAgents: () => ({ agents, loading: false, error: null, retry: () => {} }) };
});
vi.mock("@/hooks/use-group-brand-accounts", () => ({
  useGroupBrandAccounts: () => ({ accounts: [], loading: false, error: null, retry: () => {} }),
  hasActiveRoomBrandAccount: () => false,
}));
vi.mock("@/hooks/use-git-status", () => ({ useGitStatus: () => ({ status: null }) }));

const AT = "2026-12-11T10:05:00Z";
const PAGE = "a".repeat(32);
const source = { kind: "agent", id: "coder", name: "Coder" };
const NOTICE = { type: "user_notice", id: "ntc_1", title: "Durum", message: "**yarısı** bitti @coder", at: AT, source, retry_at: "0001-01-01T00:00:00Z" };
const FILE = { type: "user_file", id: "fil_1", at: AT, caption: "rapor burada", source, files: [
  { attachment_id: "f1", name: "rapor.md", mime: "text/markdown", size: 2048 },
  { attachment_id: "f2", name: "sayfa.html", mime: "text/html", size: 10 }] };
const ARTIFACT = { type: "user_artifact", id: "uar_1", at: AT, title: "Haftalık rapor", artifact_id: "art_0123456789abcdef", version: 1,
  attachment_id: PAGE, size: 51, source };

const message = (seq: number, fields: Record<string, unknown> = {}): GroupMessage => ({ seq, agent_id: "coder", type: "message",
  content: `mesaj ${seq}`, turn_id: "t1", files_ready: true, created_at: AT, ...fields }) as GroupMessage;
const delivery = (seq: number, payload: { type: string; message?: string }, fields: Record<string, unknown> = {}) =>
  message(seq, { type: payload.type, content: payload.message ?? "", delivery: payload, ...fields });
const delivered = () => [message(1, { agent_id: "user", content: "raporla" }), delivery(2, NOTICE), delivery(3, FILE), delivery(4, ARTIFACT)];

let stored: GroupMessage[];
let container: HTMLDivElement;
let root: Root;
let GroupChatScreen: typeof import("@/components/app/group-chat-screen").GroupChatScreen;

const lines = () => [...container.querySelectorAll<HTMLElement>("[data-user-notice], [data-user-file], [data-user-artifact]")];
const button = (name: string | RegExp) => [...document.querySelectorAll("button")].find((candidate) => {
  const label = candidate.getAttribute("aria-label") ?? candidate.textContent ?? "";
  return typeof name === "string" ? label === name : name.test(label);
});
const click = (name: string | RegExp) => act(async () => { button(name)!.click(); });
const open = () => act(async () => root.render(<GroupChatScreen groupId="group" projects={[]} homeDir="/home/test" userName="User"
  onDraftSent={() => {}} onDeleteGroup={async () => {}} onRoomsChanged={mocks.roomsChanged} />));
const poll = () => act(async () => { await vi.advanceTimersByTimeAsync(3_000); });

beforeEach(async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  window.localStorage.clear();
  stored = delivered();
  mocks.invoke.mockReset().mockResolvedValue({ status: 200, path: null, message: null });
  mocks.notify.mockReset().mockResolvedValue(true);
  mocks.roomsChanged.mockReset();
  mocks.post.mockReset();
  mocks.request.mockReset().mockImplementation(async (_service, _method, path: string) => {
    if (!path.includes("/messages")) return { id: "group", kind: "group", title: "Paketleme", status: "open", work_dir: "/workspace", participants: [] };
    const query = new URL(path, "http://localhost").searchParams;
    return { messages: stored.filter((entry) => entry.seq > Number(query.get("after_seq"))).slice(0, Number(query.get("limit"))) };
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("<p>rapor</p>", { status: 200 })));
  vi.spyOn(document, "hasFocus").mockReturnValue(false);
  vi.resetModules();
  ({ GroupChatScreen } = await import("@/components/app/group-chat-screen"));
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("a participant's deliveries in the group", () => {
  it("draws each as its own row with the main chat's lines, in order, with its sender", async () => {
    await open();
    expect(lines().map((line) => Object.keys(line.dataset)[0])).toEqual(["userNotice", "userFile", "userArtifact"]);
    for (const line of lines()) expect(line.querySelector("[data-user-source]")?.textContent).toBe("Coder");
    // Plain text, never markdown, and no mention is picked out of a notice.
    expect(lines()[0]!.textContent).toContain("**yarısı** bitti @coder");
    expect(lines()[0]!.querySelector(".font-medium:not([data-user-notice-title])")).toBeNull();
    expect(lines()[1]!.textContent).toContain("rapor burada");
    expect(lines()[2]!.textContent).toContain("Haftalık rapor");
  });

  it("names the sender in clean plain text, and the message's agent without one", async () => {
    stored = [delivery(1, { ...NOTICE, source: { name: "Co\u{202E}der\n<b>x</b>" } } as typeof NOTICE),
      delivery(2, { ...NOTICE, id: "ntc_2", source: undefined } as never)];
    await open();
    expect(lines().map((line) => line.querySelector("[data-user-source]")?.textContent)).toEqual(["Coder <b>x</b>", "Coder"]);
  });

  it("opens and saves files under the same safety rule", async () => {
    await open();
    expect(button("rapor.md dosyasını aç")).toBeDefined();
    expect(button("sayfa.html dosyasını aç")).toBeUndefined();
    expect(button("sayfa.html dosyasını indir")).toBeDefined();
    await click("rapor.md dosyasını aç");
    expect(mocks.invoke.mock.calls.some(([command, args]) => command === "attachment_open" && JSON.stringify(args).includes("f1"))).toBe(true);
  });

  it("shows the page in the same guarded panel, which stays open over a poll", async () => {
    vi.useFakeTimers();
    await open();
    await click(/^Haftalık rapor sayfasını göster/);
    await act(async () => { await vi.advanceTimersByTimeAsync(10); });
    stored = [...stored, message(5)];
    await poll();
    const frame = document.querySelector("iframe")!;
    expect(frame.getAttribute("sandbox")).toBe(ARTIFACT_SANDBOX);
    expect(frame.getAttribute("srcdoc")).toContain("rapor");
  });

  it("marks an older version of a page published again", async () => {
    stored = [delivery(1, ARTIFACT), delivery(2, { ...ARTIFACT, id: "uar_2", version: 2, attachment_id: "b".repeat(32) } as typeof ARTIFACT)];
    await open();
    expect(lines().map((line) => line.textContent!.includes("eski sürüm"))).toEqual([true, false]);
  });

  it("keeps the invite button above a delivery that precedes every message", async () => {
    stored = [delivery(1, NOTICE)];
    await open();
    const invite = button(/Katılımcı davet et/)!;
    expect(invite.compareDocumentPosition(lines()[0]!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  it("never hangs a changed files card on a delivery", async () => {
    stored = [delivery(1, NOTICE, { files: [{ path: "a.go", insertions: 1, deletions: 0 }] })];
    await open();
    expect(container.textContent).not.toContain("dosya düzenlendi");
  });

  it("a damaged delivery falls back to a system line that is never empty", async () => {
    stored = [
      message(1, { type: "user_file", content: "" }),
      message(2, { type: "user_artifact", content: "", delivery: { ...ARTIFACT, artifact_id: "../x" } }),
      message(3, { type: "user_notice", content: "haber metni", delivery: "bozuk" }),
      message(4, { type: "user_notice", content: " \u{200B} ", delivery: null }),
      message(5, { type: "user_unknown", content: "", delivery: FILE }),
      message(6, { type: "user_file", content: "", delivery: { ...FILE, files: "x" } }),
      message(7, { content: "Sürüyor" }),
    ];
    await open();
    expect(lines()).toHaveLength(0);
    expect(container.textContent).toContain("Sürüyor");
    const rows = [...container.querySelectorAll("time + div > div")].map((row) => row.textContent);
    expect(rows).toEqual(["Coder dosya gönderdi", "Coder sayfa hazırladı", "haber metni", "Coder haber verdi",
      "Grup sohbeti güncellendi", "Coder dosya gönderdi"]);
  });
});

describe("the system notification", () => {
  const sent = () => mocks.notify.mock.calls;
  beforeEach(() => { vi.useFakeTimers(); });

  it("is quiet about what the room already held, then tells each new one once, without its content", async () => {
    await open();
    await poll();
    expect(sent()).toEqual([]);
    stored = [...stored, delivery(5, { ...FILE, id: "fil_2" } as typeof FILE), delivery(6, { ...NOTICE, id: "ntc_2" } as typeof NOTICE),
      delivery(7, { ...ARTIFACT, id: "uar_2", version: 2 } as typeof ARTIFACT)];
    await poll();
    await poll();
    expect(sent()).toEqual([["fil_2", "Paketleme", "Coder dosya gönderdi", undefined], ["ntc_2", "Paketleme", "Coder haber verdi", undefined],
      ["uar_2", "Paketleme", "Coder sayfa hazırladı", undefined]]);
  });

  it("does not take the later pages of a long history for news", async () => {
    stored = [...Array.from({ length: 500 }, (_, index) => message(index + 1)), delivery(501, NOTICE)];
    await open();
    await poll();
    expect(sent()).toEqual([]);
    stored = [...stored, delivery(502, { ...NOTICE, id: "ntc_2" } as typeof NOTICE)];
    await poll();
    expect(sent().map(([id]) => id)).toEqual(["ntc_2"]);
  });

  it("says nothing while the window is in front, and does not make up for it later", async () => {
    stored = [message(1)];
    await open();
    vi.mocked(document.hasFocus).mockReturnValue(true);
    stored = [...stored, delivery(2, NOTICE)];
    await poll();
    vi.mocked(document.hasFocus).mockReturnValue(false);
    await poll();
    expect(sent()).toEqual([]);
  });

  it("a damaged delivery is not announced", async () => {
    stored = [message(1)];
    await open();
    stored = [...stored, message(2, { type: "user_file", content: "", delivery: { ...FILE, files: [] } })];
    await poll();
    expect(sent()).toEqual([]);
  });
});
