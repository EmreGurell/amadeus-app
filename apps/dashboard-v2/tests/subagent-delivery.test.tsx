// @vitest-environment jsdom
import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import type { Agent } from "@/lib/api";
import { harnessEventsToItems, type HarnessEvent } from "@/hooks/use-subagent-events";
import type { ChatSubagent, ChatSubagentsResponse } from "@/hooks/use-subagents";
import { ARTIFACT_SANDBOX } from "@/lib/artifact-frame";

// H7.3e-1b: what a sub-agent hands to the person is drawn in its own view; the main chat has a mark of it and, while the
// window is not in front, a system notification with a fixed text.

const mocks = vi.hoisted(() => ({ invoke: vi.fn(), request: vi.fn(), notify: vi.fn() }));
vi.mock("@tauri-apps/api/core", () => ({ invoke: mocks.invoke }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("@/lib/api", async (original) => ({ ...await original<object>(), apiJsonWithTimeout: mocks.request }));
vi.mock("@/lib/desktop-bridge", async (original) => ({ ...await original<object>(), notifyAgentNotice: mocks.notify }));

const AT = "2026-12-10T10:05:00Z";
const PAGE = "a".repeat(32);
const coder: Agent = { id: "coder", name: "Coder", brand: "codex", engine: null, disabled: false };
const source = { kind: "agent", id: "coder", name: "Coder" };
const NOTICE = { type: "user_notice", id: "ntc_1", title: "Durum", message: "**yarısı** bitti", at: AT, source, retry_at: "0001-01-01T00:00:00Z" };
const FILE = { type: "user_file", id: "fil_1", at: AT, caption: "rapor burada", source, files: [
  { attachment_id: "f1", name: "rapor.md", mime: "text/markdown", size: 2048 },
  { attachment_id: "f2", name: "sayfa.html", mime: "text/html", size: 10 }] };
const ARTIFACT = { type: "user_artifact", id: "uar_1", at: AT, title: "Haftalık rapor", artifact_id: "art_0123456789abcdef", version: 1,
  attachment_id: PAGE, size: 51, source };

const log = (...entries: [string, unknown][]): HarnessEvent[] => entries.map(([type, payload], index) => ({
  event_id: `e${index + 1}`, session_id: "room.coder", seq: index + 1, type, turn_id: "t1",
  item_id: (payload as { id?: string } | null)?.id, payload, created_at: AT }));
const delivered = () => log(["user.message", { content: "raporla" }], ["assistant.message", { content: "Hazırlıyorum" }],
  ["user_notice", NOTICE], ["user_file", FILE], ["user_artifact", ARTIFACT], ["turn.completed", {}]);

const subagent = (fields: Partial<ChatSubagent> = {}): ChatSubagent => ({ agent_id: "coder", session_id: "room.coder", task: "Raporla",
  state: "done", awaiting_approval: false, joined_at: AT, last_message: "", queued: [], ...fields });
const listOf = (...subagents: ChatSubagent[]): ChatSubagentsResponse => ({ room: { id: "r1", status: "open", created_at: AT },
  root_agent_id: "root", delivered_seq: 0, pending: [], subagents });
const last = (id: string, kind: "notice" | "file" | "artifact" = "notice", at = AT) => ({ id, at, kind });

let events: HarnessEvent[];
let container: HTMLDivElement;
let root: Root;
let SubagentsView: typeof import("@/components/app/subagents-view").SubagentsView;
let SubagentNoticeStrip: typeof import("@/components/app/subagent-notice-strip").SubagentNoticeStrip;
let useSubagentNoticeAlerts: typeof import("@/hooks/use-subagent-notice-alerts").useSubagentNoticeAlerts;
let useSubagents: typeof import("@/hooks/use-subagents").useSubagents;
let updatePreferences: typeof import("@/lib/notification-preferences").updateNotificationPreferences;

async function load() {
  vi.resetModules();
  ({ SubagentsView } = await import("@/components/app/subagents-view"));
  ({ SubagentNoticeStrip } = await import("@/components/app/subagent-notice-strip"));
  ({ useSubagentNoticeAlerts } = await import("@/hooks/use-subagent-notice-alerts"));
  ({ useSubagents } = await import("@/hooks/use-subagents"));
  ({ updateNotificationPreferences: updatePreferences } = await import("@/lib/notification-preferences"));
}
function mount() {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
}
const render = (node: ReactNode) => act(async () => root.render(node));
const button = (name: string | RegExp) => [...document.querySelectorAll("button")].find((candidate) => {
  const label = candidate.getAttribute("aria-label") ?? candidate.textContent ?? "";
  return typeof name === "string" ? label === name : name.test(label);
});
const click = (name: string | RegExp) => act(async () => { button(name)!.click(); });
const eventReads = () => mocks.request.mock.calls.filter((call) => call[2].startsWith("/v1/harness/events")).length;

beforeEach(async () => {
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  window.localStorage.clear();
  events = delivered();
  mocks.invoke.mockReset().mockResolvedValue({ status: 200, path: null, message: null });
  mocks.notify.mockReset().mockResolvedValue(true);
  mocks.request.mockReset().mockImplementation(async (_service, _method, path: string) => {
    const after = Number(new URL(path, "http://localhost").searchParams.get("after_seq"));
    return path.startsWith("/v1/harness/events") ? { events: events.filter((event) => event.seq > after) } : { messages: [] };
  });
  vi.stubGlobal("fetch", vi.fn(async () => new Response("<p>rapor</p>", { status: 200 })));
  vi.spyOn(document, "hasFocus").mockReturnValue(false);
  await load();
  mount();
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("a sub-agent's deliveries in its own view", () => {
  const open = (data = listOf(subagent()), agents = [coder]) => render(<SubagentsView data={data} agents={agents} openAgentId="coder"
    onClose={vi.fn()} onRefresh={vi.fn()} />);

  it("draws the notice, the files and the page with the main chat's lines, in order, each with its sender", async () => {
    await open();
    const lines = [...container.querySelectorAll<HTMLElement>("[data-user-notice], [data-user-file], [data-user-artifact]")];
    expect(lines.map((line) => Object.keys(line.dataset)[0])).toEqual(["userNotice", "userFile", "userArtifact"]);
    for (const line of lines) expect(line.querySelector("[data-user-source]")?.textContent).toBe("Coder");
    expect(lines[0]!.textContent).toContain("Durum");
    // Plain text, never markdown.
    expect(lines[0]!.textContent).toContain("**yarısı** bitti");
    expect(lines[1]!.textContent).toContain("rapor burada");
    expect(lines[2]!.textContent).toContain("Haftalık rapor");
    expect(container.textContent).toContain("Hazırlıyorum");
  });

  it("opens and saves files under the same safety rule", async () => {
    await open();
    expect(button("rapor.md dosyasını aç")).toBeDefined();
    expect(button("rapor.md dosyasını indir")).toBeDefined();
    expect(button("sayfa.html dosyasını aç")).toBeUndefined();
    expect(button("sayfa.html dosyasını indir")).toBeDefined();
    await click("rapor.md dosyasını aç");
    expect(mocks.invoke.mock.calls.some(([command, args]) => command === "attachment_open" && JSON.stringify(args).includes("f1"))).toBe(true);
  });

  it("shows the page in the same guarded panel", async () => {
    await open();
    await click(/^Haftalık rapor sayfasını göster/);
    await act(async () => { await new Promise((resolve) => setTimeout(resolve)); });
    const frame = document.querySelector("iframe")!;
    expect(frame.getAttribute("sandbox")).toBe(ARTIFACT_SANDBOX);
    expect(frame.getAttribute("srcdoc")).toContain("rapor");
  });

  it("marks an older version of a page the sub-agent published again", async () => {
    events = log(["user_artifact", ARTIFACT], ["user_artifact", { ...ARTIFACT, id: "uar_2", version: 2, attachment_id: "b".repeat(32) }]);
    await open();
    const pages = [...container.querySelectorAll("[data-user-artifact]")];
    expect(pages.map((page) => page.textContent!.includes("eski sürüm"))).toEqual([true, false]);
  });

  it("a sender's name is one line of plain text; without a readable one the line stands alone", async () => {
    events = log(["user_notice", { ...NOTICE, source: { name: "Co\u{202E}der\n<b>x</b>" } }], ["user_notice", { ...NOTICE, id: "ntc_2", source: { name: {} } }]);
    await open();
    const lines = [...container.querySelectorAll("[data-user-notice]")];
    expect(lines[0]!.querySelector("[data-user-source]")?.textContent).toBe("Coder <b>x</b>");
    expect(lines[1]!.querySelector("[data-user-source]")).toBeNull();
    expect(lines[1]!.textContent).toContain("bitti");
  });

  it("a damaged delivery is left out and the rest is drawn", async () => {
    events = log(["user_notice", null], ["user_notice", { id: 5, message: {} }], ["user_file", { ...FILE, files: "x" }],
      ["user_artifact", { ...ARTIFACT, artifact_id: "../x" }], ["user_artifact", []], ["assistant.message", { content: "Sürüyor" }], ["user_notice", NOTICE]);
    await open();
    expect(container.textContent).toContain("Sürüyor");
    expect(container.querySelectorAll("[data-user-notice], [data-user-file], [data-user-artifact]")).toHaveLength(1);
  });

  it("one id is one item, and the rest of the transcript keeps its places", () => {
    const items = harnessEventsToItems(log(["tool.called", { tool: "NotifyUser", call_id: "c1", input: {} }], ["user_notice", NOTICE],
      ["user_notice", NOTICE], ["tool.completed", { call_id: "c1", output: "iletildi" }]));
    expect(items.map((item) => item.kind)).toEqual(["tool", "user_notice"]);
    expect(items[0]).toMatchObject({ completed: true, output: "iletildi" });
  });

  it("reads the log again when the list tells of a delivery it does not hold yet", async () => {
    events = log(["assistant.message", { content: "İlk" }]);
    await open();
    const before = eventReads();
    events = [...events, { ...log(["user_notice", NOTICE])[0]!, seq: 2, event_id: "late" }];
    await open(listOf(subagent({ last_notice: last("ntc_1") })));
    expect(eventReads()).toBe(before + 1);
    expect(container.querySelector("[data-user-notice]")).not.toBeNull();
    await open(listOf(subagent({ last_notice: last("ntc_1") })));
    expect(eventReads()).toBe(before + 1);
  });
});

describe("the main chat's mark", () => {
  it.each([["notice", "Coder haber verdi"], ["file", "Coder dosya gönderdi"], ["artifact", "Coder sayfa hazırladı"]] as const)(
    "names who sent what in the list and in the strip (%s)", async (kind, line) => {
      const data = listOf(subagent({ last_notice: last("n1", kind) }), subagent({ agent_id: "other", session_id: "room.other" }));
      await render(<><SubagentsView data={data} agents={[coder]} onClose={vi.fn()} onRefresh={vi.fn()} />
        <SubagentNoticeStrip subagents={data.subagents} agents={[coder]} onView={vi.fn()} /></>);
      expect([...container.querySelectorAll("[data-subagent-notice]")].map((mark) => mark.textContent)).toEqual([line]);
      expect(container.querySelector('[aria-label="Yardımcı bot haberleri"]')?.textContent).toContain(line);
    });

  it("a brand participant goes by its name", async () => {
    await render(<SubagentNoticeStrip subagents={[subagent({ agent_id: "brand:claude", last_notice: last("n1") })]} agents={[]} onView={vi.fn()} />);
    expect(container.textContent).toContain("Claude haber verdi");
  });

  it("no mark without a delivery", async () => {
    await render(<SubagentNoticeStrip subagents={[subagent()]} agents={[coder]} onView={vi.fn()} />);
    expect(container.textContent).toBe("");
  });

  it("opens the newest sender's view, which takes its mark away, also after a restart; the next one shows again", async () => {
    const onView = vi.fn();
    function Chat({ subagents }: { subagents: ChatSubagent[] }) {
      const [opened, setOpened] = useState<string | null>(null);
      return <>
        <SubagentNoticeStrip subagents={subagents} agents={[coder]} onView={(id) => { onView(id); setOpened(id); }} />
        {opened && <SubagentsView data={listOf(...subagents)} agents={[coder]} openAgentId={opened} onClose={vi.fn()} onRefresh={vi.fn()} />}
      </>;
    }
    const strip = () => container.querySelector('[aria-label="Yardımcı bot haberleri"]');
    const older = subagent({ agent_id: "other", session_id: "room.other", last_notice: last("n0", "file", "2026-12-10T09:00:00Z") });
    const both = [older, subagent({ last_notice: last("n1") })];
    await render(<Chat subagents={both} />);
    expect(strip()!.textContent).toContain("Coder haber verdi");
    expect(strip()!.textContent).toContain("1 haber daha");
    await click("Görüntüle");
    expect(onView).toHaveBeenCalledExactlyOnceWith("coder");
    expect(strip()!.textContent).toContain("other dosya gönderdi");
    expect(strip()!.textContent).not.toContain("haber daha");

    // Another start of the app: ids are all that is stored.
    expect(window.localStorage.getItem("amadeus.subagent-notices-seen")).toBe('["n1"]');
    await act(async () => root.unmount());
    await load();
    mount();
    await render(<SubagentNoticeStrip subagents={both} agents={[coder]} onView={onView} />);
    expect(strip()!.textContent).not.toContain("Coder");
    await render(<SubagentNoticeStrip subagents={[subagent({ last_notice: last("n2", "artifact") })]} agents={[coder]} onView={onView} />);
    expect(strip()!.textContent).toContain("Coder sayfa hazırladı");
  });

  it("a malformed last_notice from the gateway is none", async () => {
    mocks.request.mockResolvedValue(listOf(subagent({ last_notice: { id: 5, kind: {} } as never }),
      subagent({ agent_id: "b", last_notice: { ...last("n1"), message: "gizli" } as never })));
    let data!: ChatSubagentsResponse;
    function Harness() {
      ({ data } = useSubagents({ agentId: null, agentBrand: null, cliSessionId: "c", heartbeatSessionId: null, turnActive: false }));
      return null;
    }
    await render(<Harness />);
    expect(data.subagents.map((entry) => entry.last_notice)).toEqual([undefined, last("n1")]);
  });
});

describe("the system notification", () => {
  let response: ChatSubagentsResponse;
  function Chat({ session = "c1", heartbeat = null }: { session?: string | null; heartbeat?: string | null }) {
    const { data, lastSuccessAt } = useSubagents({ agentId: null, agentBrand: null, cliSessionId: session, heartbeatSessionId: heartbeat, turnActive: true });
    useSubagentNoticeAlerts({ data, lastSuccessAt, agents: [coder], chatTitle: "Paketleme", chat: 7 });
    return null;
  }
  const answer = (value: ChatSubagentsResponse) => { response = value; };
  const poll = () => act(async () => { await vi.advanceTimersByTimeAsync(3_000); });
  const sent = () => mocks.notify.mock.calls;

  beforeEach(() => {
    vi.useFakeTimers();
    mocks.request.mockImplementation(async () => structuredClone(response));
  });

  it("is quiet about what was there when the chat was opened, then tells each new one once, without its content", async () => {
    answer(listOf(subagent({ last_notice: last("n1") })));
    await render(<Chat />);
    await poll();
    expect(sent()).toEqual([]);
    answer(listOf(subagent({ last_notice: { ...last("n2", "file"), name: "gizli.pdf" } as never })));
    await poll();
    await poll();
    expect(sent()).toEqual([["n2", "Paketleme", "Coder dosya gönderdi", 7]]);
  });

  it("keeps watching when a new chat gets its session id, and starts over in another chat", async () => {
    answer({ ...listOf(), room: null });
    await render(<Chat session={null} heartbeat="h1" />);
    answer(listOf(subagent({ last_notice: last("n1") })));
    await poll();
    expect(sent()).toHaveLength(1);
    answer(listOf(subagent({ last_notice: last("n2") })));
    await render(<Chat session="c1" heartbeat="h1" />);
    expect(sent().map(([id]) => id)).toEqual(["n1", "n2"]);
    answer({ ...listOf(subagent({ last_notice: last("n9") })), room: { id: "r2", status: "open", created_at: AT } });
    await render(<Chat session="c2" />);
    await poll();
    expect(sent()).toHaveLength(2);
  });

  it("follows the window and the agent notice preference, and does not make up for it later", async () => {
    answer(listOf(subagent()));
    await render(<Chat />);
    vi.mocked(document.hasFocus).mockReturnValue(true);
    answer(listOf(subagent({ last_notice: last("n1") })));
    await poll();
    vi.mocked(document.hasFocus).mockReturnValue(false);
    await poll();
    updatePreferences({ agentNotice: false });
    answer(listOf(subagent({ last_notice: last("n2") })));
    await poll();
    updatePreferences({ agentNotice: true });
    await poll();
    expect(sent()).toEqual([]);
    answer(listOf(subagent({ last_notice: last("n3") })));
    await poll();
    expect(sent()).toHaveLength(1);
  });

  it("two views of one chat tell of a notice once", async () => {
    answer(listOf(subagent()));
    await render(<><Chat /><Chat /></>);
    answer(listOf(subagent({ last_notice: last("n1") })));
    await poll();
    expect(sent()).toHaveLength(1);
  });

  it("a failed read is not an empty list", async () => {
    vi.spyOn(console, "warn").mockImplementation(() => {});
    answer(listOf(subagent({ last_notice: last("n1") })));
    await render(<Chat />);
    mocks.request.mockRejectedValueOnce(new Error("offline"));
    await poll();
    await poll();
    expect(sent()).toEqual([]);
  });
});
