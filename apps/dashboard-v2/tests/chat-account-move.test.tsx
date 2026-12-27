/** @vitest-environment jsdom */
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const calls: string[] = [];
const api = vi.hoisted(() => ({ apiJson: vi.fn() }));
vi.mock("@/lib/api", async () => {
  const actual = await vi.importActual<typeof import("@/lib/api")>("@/lib/api");
  return { ...actual, apiJson: api.apiJson };
});
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));

import { UsageLimitDock } from "@/components/app/usage-limit-dock";
import { ACCOUNT_MOVE_NOTE } from "@/components/app/usage-limit-card";
import { resetAccountLabelsForTests } from "@/hooks/use-account-labels";
import { useChatAccountMove, type ChatAccountMove } from "@/hooks/use-chat-account-move";
import { ApiError, type ChatSession } from "@/lib/api";
import { accountMoveAvailable, accountMoveErrorMessage, canOfferAccountMove } from "@/lib/chat-account-move";
import { GatewayMetaContext, type GatewayMeta } from "@/lib/gateway-compat";
import { findActiveUsageLimit } from "@/lib/usage-limit";
import { getResumeIntent, reloadResumeIntents, scheduleResume } from "@/lib/usage-limit-resume";
import type { TranscriptItem } from "@/lib/transcript";

let root: Root | undefined;
let container: HTMLDivElement;
const START = new Date("2026-10-27T10:00:00Z");
const RESET = "2026-10-27T11:00:00Z";
// Ids shaped like email addresses: the card must never print them.
const LIMITED = "limit.person@example.com";
const OTHER = "second.person@example.com";
const THIRD = "third.person@example.com";
const LABELS = [LIMITED, OTHER, THIRD].map((id) => ({ id, brand: "claude", active: true, provider_quota_known: false }));
const user: TranscriptItem = { id: "u1", kind: "user", text: "devam et" };
const limitItem = (fields: Partial<TranscriptItem> = {}): TranscriptItem => ({ id: "e1", kind: "error", text: "limit", code: "usage_limit",
  errorClass: "rate_limited", retryAt: RESET, retrySource: "provider", limitWindow: "five_hour", brand: "claude", account: LIMITED,
  hasFallback: true, ...fields });
const text = () => container.textContent ?? "";
const moveButton = () => container.querySelector<HTMLButtonElement>("button[data-account-move]");
const flush = async () => { await act(async () => { await Promise.resolve(); await Promise.resolve(); }); };

function stub(targets: string[], move: ChatAccountMove["move"] = async () => { calls.push("move"); }): ChatAccountMove & { loadTargets: ReturnType<typeof vi.fn>; move: ReturnType<typeof vi.fn> } {
  return { loadTargets: vi.fn(async () => targets), move: vi.fn(move) };
}

type Props = Partial<Parameters<typeof UsageLimitDock>[0]>;
async function mount(props: Props = {}, item: TranscriptItem = limitItem()) {
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
  const element = <UsageLimitDock chatKey="session:1" limit={findActiveUsageLimit([user, item])!} brand="claude" live observedAt={START}
    canSend onResume={(kind) => { calls.push(`resume:${kind}`); }} {...props} />;
  await act(async () => { root!.render(element); });
  await flush();
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  vi.useFakeTimers({ now: START, toFake: ["Date"] });
  calls.length = 0;
  window.localStorage.clear();
  reloadResumeIntents();
  resetAccountLabelsForTests(LABELS);
  api.apiJson.mockReset();
});
afterEach(async () => {
  await act(async () => { root?.unmount(); });
  root = undefined; document.body.innerHTML = ""; vi.useRealTimers();
});

describe("the usage limit card's account move", () => {
  it("offers nothing without an account move, and keeps the old line", async () => {
    await mount();
    expect(moveButton()).toBeNull();
    expect(text()).toContain("Bu sohbet bu hesaba bağlı; başka uygun hesap var.");
    expect(text()).not.toContain(ACCOUNT_MOVE_NOTE);
  });

  it("names the one other account on the button and replaces the old line", async () => {
    const move = stub([OTHER]);
    await mount({ accountMove: move });
    expect(move.loadTargets).toHaveBeenCalledTimes(1);
    expect(moveButton()?.textContent).toBe("Claude hesabı 2 ile devam et");
    expect(text()).toContain("Sohbet geçmişiyle birlikte seçtiğin hesaba geçer.");
    expect(text()).not.toContain("Bu sohbet bu hesaba bağlı");
    expect(text()).not.toContain("example.com");
  });

  it("is not offered with no fallback, no target, a chat that cannot send, or a failing target request", async () => {
    for (const [props, item, targets] of [
      [{}, limitItem({ hasFallback: false }), [OTHER]],
      [{}, limitItem(), []],
      [{ canSend: false }, limitItem(), [OTHER]],
    ] as const) {
      const move = stub([...targets]);
      await mount({ accountMove: move, ...props }, item);
      expect(moveButton()).toBeNull();
      await act(async () => { root!.unmount(); });
      document.body.innerHTML = "";
    }
    const broken = stub([OTHER]);
    broken.loadTargets.mockRejectedValue(new Error("down"));
    await mount({ accountMove: broken });
    expect(moveButton()).toBeNull();
  });

  it("asks the targets only when the offer can stand", async () => {
    const move = stub([OTHER]);
    await mount({ accountMove: move, canSend: false });
    expect(move.loadTargets).not.toHaveBeenCalled();
  });

  it("lists several accounts by label in a menu and moves to the chosen one", async () => {
    const move = stub([OTHER, THIRD]);
    await mount({ accountMove: move });
    expect(moveButton()?.textContent).toBe("Başka hesapla devam et");
    expect(container.querySelector("[role=menu]")).toBeNull();
    await act(async () => { moveButton()!.click(); });
    const items = [...container.querySelectorAll<HTMLButtonElement>("[role=menuitem]")];
    expect(items.map((item) => item.textContent)).toEqual(["Claude hesabı 2", "Claude hesabı 3"]);
    expect(text()).not.toContain("example.com");
    await act(async () => { items[1]!.click(); });
    await flush();
    expect(move.move).toHaveBeenCalledWith(THIRD);
  });

  it("falls back to a plain name for an account the list does not know, never its id", async () => {
    resetAccountLabelsForTests([]);
    await mount({ accountMove: stub(["ghost@example.com"]) });
    expect(moveButton()?.textContent).toBe("Claude hesabı ile devam et");
    expect(text()).not.toContain("ghost");
  });

  it("cancels the card's intent before it moves, then resumes by hand", async () => {
    scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: Date.parse(RESET), source: "provider", kind: "resend", account: LIMITED, brand: "claude" });
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    const move = stub([OTHER], async () => {
      calls.push(`move(intent ${getResumeIntent("session:1", "e1")?.status})`);
    });
    await mount({ accountMove: move, autoStart: false });
    await act(async () => { moveButton()!.click(); });
    await flush();
    expect(calls).toEqual(["move(intent cancelled)", "resume:resend"]);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("cancelled");
  });

  it("goes on with a continue message for a partial turn", async () => {
    await mount({ accountMove: stub([OTHER]) }, limitItem({ partial: true } as Partial<TranscriptItem>));
    await act(async () => { moveButton()!.click(); });
    await flush();
    expect(calls.filter((call) => call.startsWith("resume"))).toHaveLength(1);
  });

  it("is busy while moving and a second click does nothing", async () => {
    let finish!: () => void;
    const move = stub([OTHER], () => new Promise<void>((resolve) => { finish = resolve; }));
    await mount({ accountMove: move });
    await act(async () => { moveButton()!.click(); });
    expect(moveButton()?.disabled).toBe(true);
    expect(moveButton()?.textContent).toContain("Hesap değiştiriliyor");
    await act(async () => { moveButton()!.click(); });
    expect(move.move).toHaveBeenCalledTimes(1);
    await act(async () => { finish(); });
    await flush();
    expect(calls).toEqual(["resume:resend"]);
  });

  it("sends nothing when the person went to another chat during the move", async () => {
    let finish!: () => void;
    const move = stub([OTHER], () => new Promise<void>((resolve) => { finish = resolve; }));
    await mount({ accountMove: move });
    await act(async () => { moveButton()!.click(); });
    await act(async () => { root!.unmount(); });
    root = undefined;
    finish();
    await flush();
    expect(calls).toEqual([]);
  });

  it("keeps the card, says why in Turkish and does not resume when the move fails", async () => {
    scheduleResume({ chatKey: "session:1", limitId: "e1", resetsAt: Date.parse(RESET), source: "provider", kind: "resend", account: LIMITED, brand: "claude" });
    const move = stub([OTHER], async () => { throw new ApiError(409, JSON.stringify({ code: "chat_busy", error: "/Users/x/secret" })); });
    await mount({ accountMove: move, autoStart: false });
    await act(async () => { moveButton()!.click(); });
    await flush();
    expect(calls).toEqual([]);
    expect(container.querySelector("[data-account-move-error]")?.textContent).toBe("Sohbet şu an çalışıyor; bitince tekrar dene.");
    expect(text()).not.toContain("/Users/x");
    expect(moveButton()?.disabled).toBe(false);
    expect(getResumeIntent("session:1", "e1")?.status).toBe("scheduled");
    // Another try works.
    move.move.mockImplementation(async () => { calls.push("move"); });
    await act(async () => { moveButton()!.click(); });
    await flush();
    expect(calls).toEqual(["move", "resume:resend"]);
    expect(container.querySelector("[data-account-move-error]")).toBeNull();
  });
});

describe("what decides whether a chat can be moved", () => {
  const row = (fields: Partial<ChatSession> = {}): ChatSession => ({ id: 7, agent_id: null, brand: "claude", model: null, account_id: LIMITED,
    effort: null, fast: null, project_id: null, adhoc_workdir: null, cli_session_id: "11111111-1111-4111-8111-111111111111", title: "t",
    created_at: "2026-10-27T10:00:00Z", parent_session_id: null, ...fields });
  const meta = (caps: string[]): GatewayMeta => ({ capabilities: caps } as GatewayMeta);
  const ok = meta(["chat.stream", "chat.account_move"]);

  it("needs this Mac, a saved Claude chat with a provider session, and the capability", () => {
    expect(canOfferAccountMove({ remote: false, row: row(), meta: ok })).toBe(true);
    expect(canOfferAccountMove({ remote: true, row: row(), meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: null, meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row({ brand: "codex" }), meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row({ cli_session_id: "" }), meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row({ cli_session_id: "reserved:abc" }), meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row({ cli_session_id: "routine-result:1" }), meta: ok })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row(), meta: meta(["chat.stream"]) })).toBe(false);
    expect(canOfferAccountMove({ remote: false, row: row(), meta: null })).toBe(false);
    expect(accountMoveAvailable(ok)).toBe(true);
  });

  it("says why in Turkish from the code alone", () => {
    expect(accountMoveErrorMessage(new ApiError(409, JSON.stringify({ code: "agent_pinned" })))).toContain("botu");
    expect(accountMoveErrorMessage(new ApiError(404, JSON.stringify({ code: "session_file_missing" })))).toContain("oturum dosyası");
    expect(accountMoveErrorMessage(new ApiError(500, "not json /Users/x"))).toBe("Sohbet başka hesaba taşınamadı; sohbet eski hesapta kaldı.");
    expect(accountMoveErrorMessage(new ApiError(0, ""))).toBe("Amadeus servisine ulaşılamadı.");
  });
});

describe("moving through the hook: gateway, backend row, app state", () => {
  let rendered: ChatAccountMove | undefined;
  function Probe(props: { row: ChatSession | null; remote?: boolean; onChanged: () => void | Promise<void> }) {
    rendered = useChatAccountMove({ remote: props.remote ?? false, row: props.row, onSessionsChanged: props.onChanged });
    return null;
  }
  const row = (fields: Partial<ChatSession> = {}): ChatSession => ({ id: 7, agent_id: null, brand: "claude", model: null, account_id: LIMITED,
    effort: null, fast: null, project_id: null, adhoc_workdir: null, cli_session_id: "11111111-1111-4111-8111-111111111111", title: "t",
    created_at: "2026-10-27T10:00:00Z", parent_session_id: null, ...fields });
  const meta = { capabilities: ["chat.stream", "chat.account_move"] } as GatewayMeta;
  async function renderHook(props: { row: ChatSession | null; remote?: boolean; onChanged: () => void | Promise<void> }) {
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    const tree = (current: typeof props) => createElement(GatewayMetaContext.Provider, { value: meta }, createElement(Probe, current));
    await act(async () => { root!.render(tree(props)); });
    return async (next: typeof props) => { await act(async () => { root!.render(tree(next)); }); };
  }
  beforeEach(() => { rendered = undefined; vi.useRealTimers(); });

  it("asks the targets with the row's account as the source hint", async () => {
    api.apiJson.mockResolvedValue({ account_id: LIMITED, targets: [OTHER] });
    await renderHook({ row: row(), onChanged: () => undefined });
    expect(await rendered!.loadTargets()).toEqual([OTHER]);
    const [target, method, path] = api.apiJson.mock.calls[0]!;
    expect([target, method]).toEqual(["gateway", "GET"]);
    expect(path).toContain("/v1/chat/account-move?cli_session_id=11111111-1111-4111-8111-111111111111");
    expect(path).toContain(`from_account_id=${encodeURIComponent(LIMITED)}`);
  });

  it("copies on the gateway, then patches the row, then refreshes the app, and waits for the row to show it", async () => {
    const order: string[] = [];
    api.apiJson.mockImplementation(async (target: string, method: string, path: string, body?: unknown) => {
      order.push(`${target} ${method} ${path} ${JSON.stringify(body ?? null)}`);
      return {};
    });
    let rerender!: (next: { row: ChatSession | null; onChanged: () => void | Promise<void> }) => Promise<void>;
    let shown = false;
    const onChanged = async () => { order.push("refresh"); setTimeout(() => { shown = true; void rerender({ row: row({ account_id: OTHER }), onChanged }); }, 40); };
    rerender = await renderHook({ row: row(), onChanged });
    await rendered!.move(OTHER);
    expect(order).toEqual([
      `gateway POST /v1/chat/account-move ${JSON.stringify({ cli_session_id: "11111111-1111-4111-8111-111111111111", account_id: OTHER, from_account_id: LIMITED })}`,
      `backend PATCH /chat/sessions/7 ${JSON.stringify({ account_id: OTHER })}`,
      "refresh",
    ]);
    // move() returned only once the app's state held the new account.
    expect(shown).toBe(true);
  });

  it("goes on when only the row's PATCH fails, with a warning and no raw error text", async () => {
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    let refreshed = 0;
    api.apiJson.mockImplementation(async (_target: string, method: string) => {
      if (method === "PATCH") throw new ApiError(500, "boom /Users/x");
      return {};
    });
    await renderHook({ row: row(), onChanged: () => { refreshed += 1; } });
    await expect(rendered!.move(OTHER)).resolves.toBeUndefined();
    expect(refreshed).toBe(1);
    expect(warn).toHaveBeenCalled();
    expect(JSON.stringify(warn.mock.calls)).not.toContain("/Users/x");
    warn.mockRestore();
  });

  it("does not touch the backend row of an agent's chat", async () => {
    api.apiJson.mockResolvedValue({});
    await renderHook({ row: row({ agent_id: "hera", account_id: null }), onChanged: () => undefined });
    await rendered!.move(OTHER);
    expect(api.apiJson.mock.calls.map((call) => call[1])).toEqual(["POST"]);
  });

  it("stops at the gateway's refusal: no PATCH, no refresh", async () => {
    let refreshed = 0;
    api.apiJson.mockRejectedValue(new ApiError(409, JSON.stringify({ code: "chat_busy" })));
    await renderHook({ row: row(), onChanged: () => { refreshed += 1; } });
    await expect(rendered!.move(OTHER)).rejects.toBeInstanceOf(ApiError);
    expect(api.apiJson.mock.calls.map((call) => call[1])).toEqual(["POST"]);
    expect(refreshed).toBe(0);
  });

  it("offers nothing for a remote chat", async () => {
    await renderHook({ row: row(), remote: true, onChanged: () => undefined });
    expect(rendered).toBeUndefined();
  });
});
