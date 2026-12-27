import type { ContextBreakdown, ContextCategoryKind, ContextMessageTokens } from "@/lib/transcript";
import { locale, t } from "@amadeus/chat-core/i18n";
// How full the model's context is, from what the gateway reported for the last turn. Only a complete,
// consistent report counts: without the window there is no percentage, and a count larger than its own
// window is a broken report, not a full context. Nothing is estimated or looked up from a model table.
export type ContextLevel = "ok" | "warn" | "high";
export interface ContextUsage { tokens: number; window: number; percent: number; level: ContextLevel }

export const CONTEXT_WARN_PERCENT = 75;
export const CONTEXT_HIGH_PERCENT = 90;

const count = (value: unknown): value is number => typeof value === "number" && Number.isInteger(value) && value >= 0;

export function contextUsageOf(report: { contextTokens?: unknown; contextWindow?: unknown } | undefined): ContextUsage | null {
  if (!report || !count(report.contextTokens) || !count(report.contextWindow)) return null;
  const { contextTokens: tokens, contextWindow: window } = report;
  if (window === 0 || tokens > window) return null;
  const percent = Math.round((tokens / window) * 100);
  return { tokens, window, percent, level: percent >= CONTEXT_HIGH_PERCENT ? "high" : percent >= CONTEXT_WARN_PERCENT ? "warn" : "ok" };
}

export function formatContextTokens(value: number): string {
  if (value < 1_000) return String(value);
  return `${new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(value / 1_000)}K`;
}

interface ContextReportItem { kind: string; contextTokens?: number; contextWindow?: number; contextBreakdown?: ContextBreakdown; postTokens?: number }
export interface ContextReport { contextTokens?: number; contextWindow?: number; contextBreakdown?: ContextBreakdown }

// What the gauge draws for one turn: its last done report. A compaction after that report makes it stale; then
// only the compaction's own post size counts, against the window that report named, and without one nothing.
// (The gateway already reports a post-compaction size on the done of a turn that compacted.) That report's
// breakdown describes the context before the compaction, so it is not carried over.
export function turnContextReport(items: readonly ContextReportItem[]): ContextReport | undefined {
  let compact: ContextReportItem | undefined;
  for (let index = items.length - 1; index >= 0; index--) {
    const item = items[index];
    if (item.kind === "compact") compact ??= item;
    if (item.kind !== "done") continue;
    if (!compact) return item;
    return compact.postTokens !== undefined ? { contextTokens: compact.postTokens, contextWindow: item.contextWindow } : undefined;
  }
  return undefined;
}

// The one-line marker for a compaction: what is known, nothing guessed.
// With a compaction model set (H3.2a) it also says who wrote the summary, or why that model was not used (the
// chat's own model then summarized, or pruning alone made the room).
export function compactLabel(item: { compactTrigger?: string; preTokens?: number; postTokens?: number; compactModel?: string; compactFallback?: string }): string {
  const parts = [t("Bağlam sıkıştırıldı")];
  if (item.compactTrigger === "auto") parts.push(t("otomatik"));
  if (item.preTokens !== undefined && item.postTokens !== undefined) {
    parts.push(t("{preTokens} → {postTokens} token", { preTokens: formatContextTokens(item.preTokens), postTokens: formatContextTokens(item.postTokens) }));
  } else if (item.postTokens !== undefined) {
    parts.push(t("{postTokens} token", { postTokens: formatContextTokens(item.postTokens) }));
  }
  if (item.compactModel) parts.push(t("özet: {compactModel}", { compactModel: item.compactModel }));
  else if (item.compactFallback) parts.push(t("sıkıştırma modeli kullanılmadı: {compactFallback}", { compactFallback: item.compactFallback }));
  return parts.join(" · ");
}

// The context panel's rows, from the gateway's breakdown. Claude ids come from the CLI as they are, Codex ids are
// the gateway's own; both get their Turkish name here and nowhere else. An id this table does not know is shown as
// it came. "tone" picks the row's colour token in the panel.
export type ContextTone = "system" | "tools" | "mcp" | "agents" | "memory" | "skills" | "messages" | "cached" | "input" | "output" | "buffer" | "free" | "other";

const CATEGORY_NAMES: Record<string, { label: string; tone: ContextTone }> = {
  // Claude
  system_prompt: { label: t("Sistem istemi"), tone: "system" },
  system_tools: { label: t("Sistem araçları"), tone: "tools" },
  system_tools_deferred: { label: t("Sistem araçları (ertelenen)"), tone: "tools" },
  mcp_tools: { label: t("MCP araçları"), tone: "mcp" },
  mcp_tools_deferred: { label: t("MCP araçları (ertelenen)"), tone: "mcp" },
  mcp_instructions: { label: t("MCP talimatları"), tone: "mcp" },
  custom_agents: { label: t("Özel botlar"), tone: "agents" },
  memory_files: { label: t("Bellek dosyaları"), tone: "memory" },
  skills: { label: t("Beceriler"), tone: "skills" },
  messages: { label: t("Mesajlar"), tone: "messages" },
  autocompact_buffer: { label: t("Otomatik sıkıştırma payı"), tone: "buffer" },
  compact_buffer: { label: t("Sıkıştırma payı"), tone: "buffer" },
  free_space: { label: t("Boş"), tone: "free" },
  // Codex
  cached_input: { label: t("Önbellekte"), tone: "cached" },
  new_input: { label: t("Yeni girdi"), tone: "input" },
  output: { label: t("Çıktı"), tone: "output" },
};

const MESSAGE_PARTS: { field: keyof ContextMessageTokens; label: string }[] = [
  { field: "toolCallTokens", label: t("Araç çağrıları") },
  { field: "toolResultTokens", label: t("Araç sonuçları") },
  { field: "attachmentTokens", label: t("Ekler") },
  { field: "assistantTokens", label: t("Asistan") },
  { field: "userTokens", label: t("Kullanıcı") },
  { field: "otherTokens", label: t("Diğer") },
];

export interface ContextPanelRow {
  id: string;
  label: string;
  tone: ContextTone;
  kind: ContextCategoryKind;
  tokens: number;
  // Deferred tools are loaded on demand: listed, dimmed, and left out of the bar and the total.
  deferred: boolean;
  // Rows that open to show what they are made of (MCP servers, memory files, message parts).
  children: { label: string; tokens: number }[];
}

export function contextCategoryName(id: string): { label: string; tone: ContextTone } {
  return CATEGORY_NAMES[id] ?? { label: id, tone: "other" };
}

export function contextPanelRows(breakdown: ContextBreakdown): ContextPanelRow[] {
  return breakdown.categories.map(({ id, kind, tokens }) => {
    const { label, tone } = contextCategoryName(id);
    const children = id === "mcp_tools" ? breakdown.mcpServers.map(({ server, tokens: count }) => ({ label: server, tokens: count }))
      : id === "memory_files" ? breakdown.memoryFiles.map(({ name, tokens: count }) => ({ label: name, tokens: count }))
        : id === "messages" ? MESSAGE_PARTS.flatMap(({ field, label: part }) => {
          const count = breakdown.messages?.[field];
          return count ? [{ label: part, tokens: count }] : [];
        }) : [];
    return { id, label, tone, kind, tokens, deferred: kind === "deferred", children };
  });
}

export interface ContextBarSegment { id: string; tone: ContextTone; percent: number }
// Past this share of difference between the rows' sum and the reported total, the panel says the split is an estimate.
export const CONTEXT_ESTIMATE_DRIFT = 0.1;

// The panel's bar follows the gateway's real count, not the rows: Claude's CLI estimates its categories itself and
// their sum can be far from context_tokens. The used rows are scaled together to context_tokens, the reserve is
// drawn as reported, and what is left of the window stays empty (the bar's own background). Widths never add up
// to more than 100. "estimated" is true when the used rows miss the real total by more than CONTEXT_ESTIMATE_DRIFT;
// Codex's parts are the real numbers, so they never do. Rows of other kinds are listed but not drawn.
export function contextBar(rows: readonly ContextPanelRow[], tokens: number, window: number): { segments: ContextBarSegment[]; estimated: boolean } {
  const used = rows.filter((row) => row.kind === "used" && row.tokens > 0);
  const usedSum = used.reduce((sum, row) => sum + row.tokens, 0);
  const scale = usedSum > 0 ? tokens / usedSum : 0;
  let room = 100;
  const segments: ContextBarSegment[] = [];
  const draw = (row: ContextPanelRow, value: number) => {
    const percent = Math.min(room, (value / window) * 100);
    if (percent <= 0) return;
    room = Math.max(0, room - percent);
    segments.push({ id: row.id, tone: row.tone, percent });
  };
  for (const row of used) draw(row, row.tokens * scale);
  for (const row of rows) if (row.kind === "buffer" && row.tokens > 0) draw(row, row.tokens);
  return { segments, estimated: usedSum > 0 && Math.abs(usedSum - tokens) > tokens * CONTEXT_ESTIMATE_DRIFT };
}

export const COMPACT_BUSY_REASON = t("Tur bitince sıkıştırılabilir");

// Why the panel's compact button cannot be pressed now, or null when it can: only a chat with a provider session
// (Claude or Codex, or a native chat: an agent of a catalog "api" provider, H3.6c) that is fully idle (no turn, stop or
// save running, nothing queued, no approval waiting) compacts. "ready" is everything else a normal send needs
// (history loaded, target available, not read-only). The button itself shows only with a known context window.
export function compactDisabledReason(state: {
  hasCliSession: boolean; brand: string | null | undefined; native?: boolean; busy: boolean; queued: boolean;
  approvalWaiting: boolean; ready: boolean;
}): string | null {
  if (!state.hasCliSession) return t("Sohbet başlayınca sıkıştırılabilir");
  if (state.brand !== "claude" && state.brand !== "codex" && !state.native) return t("Bu modelde sıkıştırma yok");
  if (state.busy) return COMPACT_BUSY_REASON;
  if (state.queued) return t("Sıradaki mesajlar bitince sıkıştırılabilir");
  if (state.approvalWaiting) return t("Bekleyen onay var");
  if (!state.ready) return t("Şu an sıkıştırılamaz");
  return null;
}
