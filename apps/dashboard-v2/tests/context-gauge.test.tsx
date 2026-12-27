import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { ChatMessages } from "@/components/app/chat-messages";
import { ComposerContextIndicator, type ContextCompactControl } from "@/components/app/context-gauge";
import type { ChatSubagentsResponse } from "@/hooks/use-subagents";
import { compactDisabledReason, compactLabel, contextCategoryName, contextUsageOf, turnContextReport, type ContextReport } from "@/lib/context-usage";
import { emptyTranscript, fromWire, toWire, transcriptReducer, type TranscriptItem } from "@/lib/transcript";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn() }));
vi.mock("@tauri-apps/plugin-opener", () => ({ openUrl: vi.fn() }));
vi.mock("use-stick-to-bottom", () => ({ useStickToBottomContext: () => ({ isAtBottom: true }) }));
vi.mock("@/components/ai-elements/conversation", () => ({
  Conversation: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationContent: ({ children }: { children: ReactNode }) => <div>{children}</div>,
  ConversationEmptyState: () => null,
}));

let root: Root | undefined;
let container: HTMLDivElement;
afterEach(async () => { if (root) await act(async () => root?.unmount()); root = undefined; document.body.innerHTML = ""; });
const noSubagents = { room: null, root_agent_id: "", delivered_seq: 0, pending: [], subagents: [] } as unknown as ChatSubagentsResponse;

function mount(items: TranscriptItem[]) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<ChatMessages items={items} loading={false} sending={false} approvalPending={[]}
    assistant={{ label: "Claude" }} canRetry={false} canEditMessages={false} decideApproval={vi.fn()} onRetry={vi.fn()}
    onForkEdit={vi.fn()} agents={[]} subagents={noSubagents} subagentEvents={[]} deliveryLimitReached={false}
    deliveryDisabled={false} onDeliverPending={vi.fn()} onOpenSubagents={vi.fn()} onEditingChange={vi.fn()} />));
}
// The composer draws the indicator from the chat's items, the way ChatScreen does.
function mountIndicator(items: TranscriptItem[], props: { compacting?: boolean; compact?: ContextCompactControl } = {}) {
  mountReport(turnContextReport(items), props);
}
function mountReport(report: ContextReport | undefined, props: { compacting?: boolean; compact?: ContextCompactControl } = {}) {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  act(() => root?.render(<ComposerContextIndicator report={report} {...props} />));
}
const indicator = () => container.querySelector<HTMLButtonElement>("button[data-context-indicator]");
const panel = () => document.querySelector<HTMLElement>("[data-context-panel]");
const turn = (n: number, done: Partial<TranscriptItem>): TranscriptItem[] => [
  { id: `u${n}`, kind: "user", text: "soru" }, { id: `a${n}`, kind: "text", text: "yanıt" },
  { id: `d${n}`, kind: "done", inputTokens: 10, outputTokens: 5, ...done },
];

it("computes fill and level only from a complete, consistent report", () => {
  expect(contextUsageOf({ contextTokens: 50_000, contextWindow: 200_000 })).toEqual({ tokens: 50_000, window: 200_000, percent: 25, level: "ok" });
  expect(contextUsageOf({ contextTokens: 150_000, contextWindow: 200_000 })?.level).toBe("warn");
  expect(contextUsageOf({ contextTokens: 180_000, contextWindow: 200_000 })?.level).toBe("high");
  expect(contextUsageOf({ contextTokens: 200_000, contextWindow: 200_000 })?.percent).toBe(100);
});

it.each([
  [undefined], [{}], [{ contextTokens: 10 }], [{ contextWindow: 100 }], [{ contextTokens: 10, contextWindow: 0 }],
  [{ contextTokens: 101, contextWindow: 100 }], [{ contextTokens: -1, contextWindow: 100 }], [{ contextTokens: 1.5, contextWindow: 100 }],
  [{ contextTokens: "10", contextWindow: 100 }], [{ contextTokens: Number.NaN, contextWindow: 100 }],
])("reports nothing for %j (no invented number)", (report) => { expect(contextUsageOf(report as never)).toBeNull(); });

it("keeps the gateway's context numbers on the done item, and leaves them off when absent", () => {
  const withReport = transcriptReducer(emptyTranscript, { type: "event", id: "d", event: { type: "done", context_tokens: 40, context_window: 100 } });
  expect(withReport.items[0]).toMatchObject({ kind: "done", contextTokens: 40, contextWindow: 100 });
  const without = transcriptReducer(emptyTranscript, { type: "event", id: "d", event: { type: "done", input_tokens: 5 } });
  expect(without.items[0]).not.toHaveProperty("contextTokens");
  expect(without.items[0]).not.toHaveProperty("contextWindow");
});

it("keeps the context gauge out of the transcript; the composer shows it", () => {
  mount([...turn(1, { contextTokens: 10, contextWindow: 100 }), ...turn(2, { contextTokens: 80, contextWindow: 100 })]);
  expect(container.querySelector("[data-context-indicator]")).toBeNull();
  expect(container.textContent).not.toContain("Bağlam");
});

it("shows the newest report in the composer, warns when it is filling, with the counts on hover", () => {
  mountIndicator([...turn(1, { contextTokens: 10, contextWindow: 100 }), ...turn(2, { contextTokens: 80, contextWindow: 100 })]);
  const buttons = container.querySelectorAll("button[data-context-indicator]");
  expect(buttons).toHaveLength(1);
  expect(buttons[0].getAttribute("aria-label")).toBe("Bağlam doluyor · %80 · 80 / 100 token");
  expect(buttons[0].getAttribute("title")).toBe("Bağlam doluyor · %80 · 80 / 100 token");
  expect(buttons[0].getAttribute("data-context-level")).toBe("warn");
  expect(buttons[0].getAttribute("aria-expanded")).toBe("false");
  expect(buttons[0].textContent).toBe("%80");
});

it("shows a calm percentage below the warning level", () => {
  mountIndicator(turn(1, { contextTokens: 31_000, contextWindow: 200_000 }));
  expect(indicator()?.getAttribute("title")).toBe("Bağlam %16 dolu · 31K / 200K token");
  expect(indicator()?.getAttribute("data-context-level")).toBe("ok");
});

it("shows no indicator when the gateway reported no context numbers", () => {
  mountIndicator(turn(1, {}));
  expect(indicator()).toBeNull();
  expect(container.textContent).toBe("");
});

it("labels a compaction with only what was reported", () => {
  expect(compactLabel({})).toBe("Bağlam sıkıştırıldı");
  expect(compactLabel({ compactTrigger: "manual", preTokens: 152_000, postTokens: 31_000 })).toBe("Bağlam sıkıştırıldı · 152K → 31K token");
  expect(compactLabel({ compactTrigger: "auto", preTokens: 152_000, postTokens: 31_000 })).toBe("Bağlam sıkıştırıldı · otomatik · 152K → 31K token");
  expect(compactLabel({ compactTrigger: "auto", preTokens: 152_000 })).toBe("Bağlam sıkıştırıldı · otomatik");
  expect(compactLabel({ postTokens: 31_000 })).toBe("Bağlam sıkıştırıldı · 31K token");
});

it("says which model wrote a native summary, or why the chat's own model did (H3.2a)", () => {
  expect(compactLabel({ compactTrigger: "auto", compactModel: "qwen3:8b" })).toBe("Bağlam sıkıştırıldı · otomatik · özet: qwen3:8b");
  expect(compactLabel({ compactFallback: "yan iş modeli boş özet döndürdü" }))
    .toBe("Bağlam sıkıştırıldı · sıkıştırma modeli kullanılmadı: yan iş modeli boş özet döndürdü");
});

it("draws a compaction as one quiet separator line inside the turn", () => {
  mount([{ id: "u1", kind: "user", text: "/compact" },
    { id: "c1", kind: "compact", compactTrigger: "manual", preTokens: 152_000, postTokens: 31_000 },
    { id: "d1", kind: "done", contextTokens: 31_000, contextWindow: 200_000 }]);
  const markers = container.querySelectorAll('[data-compact-marker][role="separator"]');
  expect(markers).toHaveLength(1);
  expect(markers[0].getAttribute("aria-label")).toBe("Bağlam sıkıştırıldı · 152K → 31K token");
  expect(markers[0].textContent).toBe("Bağlam sıkıştırıldı · 152K → 31K token");
});

it("never shows the pre-compaction fill once a compaction follows the last report", () => {
  const full: TranscriptItem = { id: "d1", kind: "done", contextTokens: 180_000, contextWindow: 200_000 };
  expect(turnContextReport([full])).toBe(full);
  expect(turnContextReport([full, { id: "c1", kind: "compact", postTokens: 31_000 }]))
    .toEqual({ contextTokens: 31_000, contextWindow: 200_000 });
  expect(turnContextReport([full, { id: "c1", kind: "compact", preTokens: 180_000 }])).toBeUndefined();
  expect(turnContextReport([{ id: "c1", kind: "compact", postTokens: 31_000 }])).toBeUndefined(); // no done yet: no gauge
  const fresh: TranscriptItem = { id: "d2", kind: "done", contextTokens: 33_000, contextWindow: 200_000 };
  expect(turnContextReport([{ id: "c1", kind: "compact", postTokens: 31_000 }, fresh])).toBe(fresh);

  mountIndicator([{ id: "u1", kind: "user", text: "soru" }, full, { id: "c1", kind: "compact" }]);
  expect(indicator()).toBeNull();
  expect(container.textContent).not.toContain("%90");
});

it("brings the gauge and the marker back when a saved chat is reopened", () => {
  let state = transcriptReducer(emptyTranscript, { type: "user", id: "u1", text: "soru" });
  state = transcriptReducer(state, { type: "event", id: "c1", event: { type: "compact", compact_trigger: "auto", pre_tokens: 152_000, post_tokens: 31_000 } });
  state = transcriptReducer(state, { type: "event", id: "t1", event: { type: "text", delta: "yanıt" } });
  state = transcriptReducer(state, { type: "event", id: "d1", event: { type: "done", context_tokens: 40_000, context_window: 200_000 } });
  // What the backend hands back on reload: the saved rows, through JSON.
  const reopened = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  mount(reopened);
  expect(container.querySelector("[data-compact-marker]")?.textContent).toBe("Bağlam sıkıştırıldı · otomatik · 152K → 31K token");
  act(() => root?.unmount()); root = undefined; document.body.innerHTML = "";
  mountIndicator(reopened);
  expect(indicator()?.textContent).toBe("%20");
});

const claudeReport: ContextReport = {
  contextTokens: 50_000, contextWindow: 200_000,
  contextBreakdown: {
    source: "claude",
    categories: [
      { id: "system_prompt", kind: "used", tokens: 3_000 },
      { id: "system_tools", kind: "used", tokens: 12_000 },
      { id: "system_tools_deferred", kind: "deferred", tokens: 9_000 },
      { id: "mcp_tools", kind: "used", tokens: 5_000 },
      { id: "memory_files", kind: "used", tokens: 800 },
      { id: "messages", kind: "used", tokens: 29_200 },
      { id: "brand_new_category", kind: "used", tokens: 0 },
      { id: "autocompact_buffer", kind: "buffer", tokens: 33_000 },
      { id: "free_space", kind: "free", tokens: 117_000 },
    ],
    mcpServers: [{ server: "amadeus", tokens: 3_800 }, { server: "github", tokens: 1_200 }],
    memoryFiles: [{ name: "CLAUDE.md", tokens: 800 }],
    messages: { toolCallTokens: 2_000, toolResultTokens: 20_000, attachmentTokens: 0, assistantTokens: 4_000, userTokens: 3_200 },
    autocompactThreshold: 167_000,
  },
};
const codexReport: ContextReport = {
  contextTokens: 15_000, contextWindow: 258_000,
  contextBreakdown: { source: "codex", categories: [
    { id: "cached_input", kind: "used", tokens: 9_000 }, { id: "new_input", kind: "used", tokens: 4_000 },
    { id: "output", kind: "used", tokens: 2_000 }, { id: "free_space", kind: "free", tokens: 243_000 },
  ], mcpServers: [], memoryFiles: [] },
};
const idleCompact = (onCompact = vi.fn()): ContextCompactControl => ({ disabledReason: null, onCompact });
const press = (element: Element | null | undefined) => act(() => { (element as HTMLElement).click(); });
const rowOf = (id: string) => panel()?.querySelector<HTMLElement>(`[data-context-row="${id}"]`);
const rowLabels = () => [...panel()!.querySelectorAll("[data-context-row]")].map((row) => row.textContent);

it("opens the panel from the indicator and closes it with Escape, back on the button", async () => {
  mountReport(claudeReport, { compact: idleCompact() });
  const button = indicator()!;
  expect(button.tagName).toBe("BUTTON");
  expect(button.type).toBe("button");
  expect(panel()).toBeNull();
  button.focus();
  press(button); // what Enter or Space does on a native button
  expect(button.getAttribute("aria-expanded")).toBe("true");
  expect(panel()?.getAttribute("aria-label")).toBe("Bağlam");
  expect(button.getAttribute("aria-controls")).toBe(panel()?.id);
  act(() => { panel()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })); });
  expect(panel()).toBeNull();
  expect(button.getAttribute("aria-expanded")).toBe("false");
  await act(async () => { await vi.waitFor(() => expect(document.activeElement).toBe(button)); });
});

it("draws a Claude breakdown: Turkish names, a bar without deferred or empty rows, servers and message parts on demand", () => {
  mountReport(claudeReport, { compact: idleCompact() });
  press(indicator());
  expect(panel()?.querySelector("p")?.textContent).toBe("Bağlam %25 · 50K / 200K token");
  expect(rowLabels()).toEqual([
    "Sistem istemi3K", "Sistem araçları12K", "Sistem araçları (ertelenen)9K", "MCP araçları5K", "Bellek dosyaları800",
    "Mesajlar29,2K", "brand_new_category0", "Otomatik sıkıştırma payı33K", "Boş117K",
  ]);
  const segments = [...panel()!.querySelectorAll<HTMLElement>("[data-context-segment]")];
  // Free space is the bar's own background, not a segment.
  expect(segments.map((segment) => segment.dataset.contextSegment)).toEqual(
    ["system_prompt", "system_tools", "mcp_tools", "memory_files", "messages", "autocompact_buffer"]);
  expect(segments[0].style.width).toBe("1.5%");
  expect(panel()?.querySelector('[role="meter"]')?.getAttribute("aria-valuenow")).toBe("25");
  expect(panel()?.querySelector("[data-context-estimate]")).toBeNull(); // the rows add up to the real total
  // Deferred: dimmed and said to be outside the total.
  expect(rowOf("system_tools_deferred")?.className).toContain("opacity-50");
  expect(rowOf("system_tools_deferred")?.title).toBe("Gerektiğinde yüklenir; toplama dahil değil");
  expect(rowOf("system_tools")?.hasAttribute("data-deferred")).toBe(false);
  // MCP servers open and close.
  const mcpToggle = rowOf("mcp_tools")!.querySelector("button")!;
  expect(mcpToggle.getAttribute("aria-expanded")).toBe("false");
  expect(rowOf("mcp_tools")!.textContent).not.toContain("github");
  press(mcpToggle);
  expect(mcpToggle.getAttribute("aria-expanded")).toBe("true");
  expect(rowOf("mcp_tools")!.textContent).toContain("amadeus3,8K");
  expect(rowOf("mcp_tools")!.textContent).toContain("github1,2K");
  press(mcpToggle);
  expect(rowOf("mcp_tools")!.textContent).not.toContain("github");
  // Message parts: only the ones with tokens.
  press(rowOf("messages")!.querySelector("button"));
  const parts = [...rowOf("messages")!.querySelectorAll("ul li")].map((part) => part.textContent);
  expect(parts).toEqual(["Araç çağrıları2K", "Araç sonuçları20K", "Asistan4K", "Kullanıcı3,2K"]);
  expect(panel()?.textContent).toContain("Otomatik sıkıştırma 167K token'da başlar");
});

it("draws a Codex breakdown with its own names", () => {
  mountReport(codexReport);
  press(indicator());
  expect(rowLabels()).toEqual(["Önbellekte9K", "Yeni girdi4K", "Çıktı2K", "Boş243K"]);
  expect(panel()?.querySelectorAll("[data-context-row] button")).toHaveLength(0);
  expect(panel()?.querySelector("[data-context-compact]")).toBeNull(); // no compact control given
  // Codex's parts are the real numbers: drawn as they are, no estimate note.
  const widths = [...panel()!.querySelectorAll<HTMLElement>("[data-context-segment]")].map((segment) => parseFloat(segment.style.width));
  expect(widths.reduce((sum, width) => sum + width, 0)).toBeCloseTo((15_000 / 258_000) * 100, 6);
  expect(panel()?.querySelector("[data-context-estimate]")).toBeNull();
});

const barWidths = () => [...panel()!.querySelectorAll<HTMLElement>("[data-context-segment]")]
  .map((segment) => [segment.dataset.contextSegment, parseFloat(segment.style.width)] as const);

it("draws the bar to the real total when the CLI's estimate is far from it (6620 / 3654), rows as reported", () => {
  // A real Claude report: the CLI's categories add up to 6,620 while the context really holds 3,654.
  const report: ContextReport = { contextTokens: 3_654, contextWindow: 200_000, contextBreakdown: { source: "claude", categories: [
    { id: "system_prompt", kind: "used", tokens: 2_620 }, { id: "system_tools", kind: "used", tokens: 3_000 },
    { id: "messages", kind: "used", tokens: 1_000 }, { id: "autocompact_buffer", kind: "buffer", tokens: 33_000 },
    { id: "free_space", kind: "free", tokens: 160_380 },
  ], mcpServers: [], memoryFiles: [] } };
  mountReport(report);
  press(indicator());
  expect(panel()?.querySelector("p")?.textContent).toBe("Bağlam %2 · 3,7K / 200K token");
  expect(rowLabels()).toEqual(["Sistem istemi2,6K", "Sistem araçları3K", "Mesajlar1K", "Otomatik sıkıştırma payı33K", "Boş160,4K"]);
  const widths = barWidths();
  const used = widths.filter(([id]) => id !== "autocompact_buffer").reduce((sum, [, width]) => sum + width, 0);
  expect(used).toBeCloseTo((3_654 / 200_000) * 100, 6);
  expect(widths.find(([id]) => id === "autocompact_buffer")?.[1]).toBeCloseTo(16.5, 6);
  expect(widths.reduce((sum, [, width]) => sum + width, 0)).toBeLessThanOrEqual(100);
  // Each part keeps its share of the estimate.
  expect(widths[0][1] / widths[1][1]).toBeCloseTo(2_620 / 3_000, 6);
  expect(panel()?.querySelector("[data-context-estimate]")?.textContent).toBe("Dağılım tahminidir; gerçek toplam 3,7K token");
});

it("never draws past the window when the categories add up to more than it", () => {
  const report: ContextReport = { contextTokens: 150_000, contextWindow: 200_000, contextBreakdown: { source: "claude", categories: [
    { id: "system_tools", kind: "used", tokens: 50_000 }, { id: "messages", kind: "used", tokens: 200_000 },
    { id: "autocompact_buffer", kind: "buffer", tokens: 60_000 },
  ], mcpServers: [], memoryFiles: [] } };
  mountReport(report);
  press(indicator());
  const widths = barWidths();
  expect(widths.filter(([id]) => id !== "autocompact_buffer").reduce((sum, [, width]) => sum + width, 0)).toBeCloseTo(75, 6);
  // The reserve gets only what is left of the window.
  expect(widths.find(([id]) => id === "autocompact_buffer")?.[1]).toBeCloseTo(25, 6);
  expect(widths.reduce((sum, [, width]) => sum + width, 0)).toBeLessThanOrEqual(100);
  expect(widths.every(([, width]) => width > 0)).toBe(true);
  expect(rowLabels()).toContain("Mesajlar200K");
  expect(panel()?.querySelector("[data-context-estimate]")?.textContent).toBe("Dağılım tahminidir; gerçek toplam 150K token");
});

it("names every id it knows in one table and shows an unknown id as it came", () => {
  expect(contextCategoryName("mcp_instructions").label).toBe("MCP talimatları");
  expect(contextCategoryName("custom_agents").label).toBe("Özel botlar");
  expect(contextCategoryName("skills").label).toBe("Beceriler");
  expect(contextCategoryName("compact_buffer").label).toBe("Sıkıştırma payı");
  expect(contextCategoryName("mcp_tools_deferred").label).toBe("MCP araçları (ertelenen)");
  expect(contextCategoryName("something_new")).toEqual({ label: "something_new", tone: "other" });
});

it("shows only the total and a short note without a breakdown", () => {
  mountReport({ contextTokens: 31_000, contextWindow: 200_000 }, { compact: idleCompact() });
  press(indicator());
  expect(panel()?.querySelector("p")?.textContent).toBe("Bağlam %16 · 31K / 200K token");
  expect(panel()?.textContent).toContain("Ayrıntı bir sonraki turdan sonra görünür");
  expect(panel()?.querySelector("[data-context-row]")).toBeNull();
  expect(panel()?.querySelector('[role="meter"]')).toBeNull();
});

it("drops a stale breakdown once a compaction follows its report", () => {
  const done: TranscriptItem = { id: "d1", kind: "done", ...claudeReport };
  expect(turnContextReport([done])?.contextBreakdown).toBe(claudeReport.contextBreakdown);
  expect(turnContextReport([done, { id: "c1", kind: "compact", postTokens: 31_000 }])).toEqual({ contextTokens: 31_000, contextWindow: 200_000 });
});

it("compacts from the panel and closes it", () => {
  const onCompact = vi.fn();
  mountReport(claudeReport, { compact: idleCompact(onCompact) });
  press(indicator());
  const button = panel()!.querySelector<HTMLButtonElement>("[data-context-compact]")!;
  expect(button.textContent).toBe("Sıkıştır");
  expect(button.disabled).toBe(false);
  press(button);
  expect(onCompact).toHaveBeenCalledTimes(1);
  expect(panel()).toBeNull();
});

it("returns focus to the composer once the indicator gives way to Sıkıştırılıyor…", async () => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  const textarea = document.createElement("textarea");
  document.body.appendChild(textarea);
  const render = (compacting: boolean) => root?.render(<ComposerContextIndicator report={claudeReport} compacting={compacting}
    compact={{ disabledReason: null, onCompact: () => render(true), returnFocus: () => textarea.focus() }} />);
  act(() => render(false));
  indicator()!.focus();
  press(indicator());
  press(panel()!.querySelector("[data-context-compact]"));
  expect(indicator()).toBeNull();
  expect(container.querySelector('[role="status"]')?.textContent).toBe("Sıkıştırılıyor…");
  await act(async () => { await vi.waitFor(() => expect(document.activeElement).toBe(textarea)); });
});

it("keeps neighbouring bar colours apart: distinct steps and a hairline between segments", () => {
  const report: ContextReport = { contextTokens: 30_000, contextWindow: 200_000, contextBreakdown: { source: "claude", categories: [
    { id: "custom_agents", kind: "used", tokens: 10_000 }, { id: "memory_files", kind: "used", tokens: 10_000 },
    { id: "skills", kind: "used", tokens: 10_000 }], mcpServers: [], memoryFiles: [] } };
  mountReport(report);
  press(indicator());
  const bar = panel()!.querySelector<HTMLElement>('[role="meter"]')!;
  expect(bar.className).toContain("gap-px");
  const colours = [...bar.querySelectorAll<HTMLElement>("[data-context-segment]")].map((segment) =>
    segment.className.split(" ").find((name) => name.startsWith("bg-")));
  expect(new Set(colours).size).toBe(3);
});

it("keeps the compact button disabled with its reason", () => {
  const onCompact = vi.fn();
  mountReport(claudeReport, { compact: { disabledReason: "Tur bitince sıkıştırılabilir", onCompact } });
  press(indicator());
  const button = panel()!.querySelector<HTMLButtonElement>("[data-context-compact]")!;
  expect(button.disabled).toBe(true);
  expect(document.getElementById(button.getAttribute("aria-describedby")!)?.textContent).toBe("Tur bitince sıkıştırılabilir");
  press(button);
  expect(onCompact).not.toHaveBeenCalled();
});

it("enables compaction only for an idle chat with a Claude or Codex session", () => {
  const idle = { hasCliSession: true, brand: "claude", busy: false, queued: false, approvalWaiting: false, ready: true };
  expect(compactDisabledReason(idle)).toBeNull();
  expect(compactDisabledReason({ ...idle, brand: "codex" })).toBeNull();
  expect(compactDisabledReason({ ...idle, hasCliSession: false })).toBe("Sohbet başlayınca sıkıştırılabilir");
  expect(compactDisabledReason({ ...idle, brand: "ollama" })).toBe("Bu modelde sıkıştırma yok");
  expect(compactDisabledReason({ ...idle, busy: true })).toBe("Tur bitince sıkıştırılabilir");
  expect(compactDisabledReason({ ...idle, queued: true })).toBe("Sıradaki mesajlar bitince sıkıştırılabilir");
  expect(compactDisabledReason({ ...idle, approvalWaiting: true })).toBe("Bekleyen onay var");
  expect(compactDisabledReason({ ...idle, ready: false })).toBe("Şu an sıkıştırılamaz");
});

it("says Sıkıştırılıyor… in place of the indicator while compacting, report or not", () => {
  mountReport(claudeReport, { compacting: true, compact: idleCompact() });
  expect(indicator()).toBeNull();
  expect(container.querySelector('[role="status"]')?.textContent).toBe("Sıkıştırılıyor…");
  act(() => root?.unmount()); root = undefined; document.body.innerHTML = "";
  mountReport(undefined, { compacting: true });
  expect(container.textContent).toBe("Sıkıştırılıyor…");
});

it("brings a breakdown back when a saved chat is reopened", () => {
  const state = transcriptReducer(emptyTranscript, { type: "event", id: "d1", event: { type: "done", context_tokens: 15_000,
    context_window: 258_000, context_breakdown: { source: "codex", categories: [{ id: "cached_input", kind: "used", tokens: 9_000 }] } } });
  const reopened = fromWire(JSON.parse(JSON.stringify(toWire(state.items))));
  mountIndicator(reopened);
  press(indicator());
  expect(rowLabels()).toEqual(["Önbellekte9K"]);
});
