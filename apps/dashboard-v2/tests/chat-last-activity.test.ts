import { subscribeToChatChanges } from "@/components/app/chat-change-stream";
import { parseChangeStreamLine } from "@/components/app/change-stream";
import { groupSessionsByProject } from "@/components/app/chat-session-groups";
import type { ChatSession } from "@/lib/api";
import { automationNoticeWatch } from "@/lib/automation-notices";
import { getUnreadChatSessionIds, markChatResultDelivered, markChatTurnRead } from "@/lib/chat-session-runtime";
import { projectChatsFor } from "@/lib/project-chats";

// H7.2f: the list follows the last activity, and a result that lands in a closed chat is unread.

const session = (id: number, created_at: string, last_activity_at?: string | null) => ({
  id, title: `Sohbet ${id}`, created_at, ...(last_activity_at !== undefined ? { last_activity_at } : {}),
  project_id: null, parent_session_id: null,
});
const idsOf = (groups: ReturnType<typeof groupSessionsByProject>) => groups.flatMap((group) => group.threads.map((thread) => thread.id));

describe("the chat list order", () => {
  it("sorts by the last activity, not by creation", () => {
    const groups = groupSessionsByProject([], [
      session(1, "2026-12-01T09:00:00.000Z", "2026-12-13T09:00:00.000Z"),
      session(2, "2026-12-10T09:00:00.000Z", "2026-12-10T09:00:00.000Z"),
      session(3, "2026-12-12T09:00:00.000Z"),
    ]);
    expect(idsOf(groups)).toEqual([1, 3, 2]);
    expect(groups[0].threads[0].updatedAt).toBe("2026-12-13T09:00:00.000Z");
  });

  it("falls back to created_at without the field (an older backend) and for null", () => {
    expect(idsOf(groupSessionsByProject([], [
      session(1, "2026-12-01T09:00:00.000Z"), session(2, "2026-12-02T09:00:00.000Z", null), session(3, "2026-12-03T09:00:00.000Z"),
    ]))).toEqual([3, 2, 1]);
  });

  it("settles equal times by id, newest id first", () => {
    const same = "2026-12-13T09:00:00.000Z";
    expect(idsOf(groupSessionsByProject([], [session(4, same), session(9, same), session(6, same, same)]))).toEqual([9, 6, 4]);
  });

  it("orders a project's chats the same way", () => {
    const chat = (id: number, created_at: string, last?: string) => ({ id, created_at, last_activity_at: last ?? null, chat_project_id: 3, title: `c${id}` }) as unknown as ChatSession;
    expect(projectChatsFor([chat(1, "2026-12-01T09:00:00.000Z", "2026-12-13T09:00:00.000Z"), chat(2, "2026-12-05T09:00:00.000Z")], 3).map((row) => row.id)).toEqual([1, 2]);
  });
});

describe("a delivered result, on the change stream", () => {
  const stream = () => {
    let onLine: (line: string) => void = () => undefined;
    const api = (_s: string, _m: string, _p: string, _b: unknown, listener: (line: string) => void) => {
      onLine = listener;
      return { done: new Promise<void>(() => {}), cancel: async () => undefined };
    };
    return { api: api as never, send: (data: string) => { onLine("event: change"); onLine(`data: ${data}`); } };
  };

  it("is a change kind the parser keeps", () => {
    expect(parseChangeStreamLine('data: {"id":5,"collection":"chat_sessions","entity_id":"8","kind":"delivered","created_at":"2026-12-13T09:00:00.000Z"}', "change"))
      .toMatchObject({ type: "change", change: { entityId: "8", kind: "delivered" } });
  });

  it("goes to the delivered handler only, and still refreshes the list", async () => {
    const { api, send } = stream();
    const touched: unknown[] = []; const delivered: unknown[] = []; let refreshes = 0;
    const stop = subscribeToChatChanges(api, () => { refreshes += 1; }, () => undefined,
      (id, touch) => touched.push([id, touch]), (id, at) => delivered.push([id, at]));
    send('{"id":5,"collection":"chat_sessions","entity_id":"8","kind":"delivered","created_at":"2026-12-13T09:00:00.000Z"}');
    await new Promise((resolve) => setTimeout(resolve, 220));
    expect(delivered).toEqual([[8, "2026-12-13T09:00:00.000Z"]]);
    expect(touched).toEqual([]);
    expect(refreshes).toBe(1);
    stop();
  });
});

describe("unread for a delivered result", () => {
  afterEach(() => { markChatTurnRead(41); markChatTurnRead(42); });

  it("marks a chat that is not open, and leaves an open one alone", () => {
    markChatResultDelivered(41, false);
    markChatResultDelivered(42, true);
    expect(getUnreadChatSessionIds().has(41)).toBe(true);
    expect(getUnreadChatSessionIds().has(42)).toBe(false);
  });
});

describe("an open chat is read on its own change events", () => {
  const ordinary = (id: number) => ({ id, cli_session_id: "cli-ordinary", title: "S", created_at: "2026-12-13T09:00:00.000Z" }) as unknown as ChatSession;
  const settle = () => new Promise((resolve) => setTimeout(resolve));

  it("reads on a plain update (another device wrote), and once for an updated + delivered pair", async () => {
    const read = vi.fn(async () => []);
    const watch = automationNoticeWatch({ read, onRead: vi.fn(), onNews: vi.fn(), isOpen: () => true });
    watch.list([ordinary(5)]);
    watch.touch(5, { kind: "updated" });
    await settle();
    expect(read).toHaveBeenCalledTimes(1);
    watch.touch(5, { kind: "updated" });
    watch.touch(5, { kind: "updated", delivered: true });
    await settle();
    expect(read).toHaveBeenCalledTimes(2);
  });
});
