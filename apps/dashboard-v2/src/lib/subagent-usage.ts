import { formatContextTokens } from "@/lib/context-usage";
import { locale, t } from "@amadeus/chat-core/i18n";

// What a sub-agent's turns spent, as the gateway sums it from the receipt lines
// that carry the room link (H6.1e). cost_usd is null when no turn reported a
// cost; cost_estimated says the sum is partial (some turns reported none).
export interface SubagentUsage {
  turns: number;
  input_tokens: number;
  output_tokens: number;
  cache_read_input_tokens: number;
  cost_usd: number | null;
  cost_estimated: boolean;
}

function count(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

// Anything that is not the gateway's shape is no data at all, never a half-shown line.
export function parseSubagentUsage(raw: unknown): SubagentUsage | undefined {
  if (!raw || typeof raw !== "object") return undefined;
  const value = raw as Record<string, unknown>;
  const turns = count(value.turns);
  const input = count(value.input_tokens);
  const output = count(value.output_tokens);
  if (turns === null || input === null || output === null) return undefined;
  return {
    turns, input_tokens: input, output_tokens: output,
    cache_read_input_tokens: count(value.cache_read_input_tokens) ?? 0,
    cost_usd: count(value.cost_usd),
    cost_estimated: value.cost_estimated === true,
  };
}

function formatCost(value: number): string {
  const digits = value < 0.1 ? 3 : 2;
  return new Intl.NumberFormat(locale(), { minimumFractionDigits: 2, maximumFractionDigits: digits }).format(value);
}

// "3 tur · 12,4K giriş · 1,8K çıkış · 0,04 $" ("≥ 0,04 $" when the sum is partial); null when there is nothing to show.
export function formatSubagentUsage(usage: SubagentUsage | undefined): string | null {
  if (!usage || usage.turns <= 0) return null;
  const parts = [t("{turns} tur", { turns: usage.turns }), t("{inputtokens} giriş", { inputtokens: formatContextTokens(usage.input_tokens) }), t("{outputtokens} çıkış", { outputtokens: formatContextTokens(usage.output_tokens) })];
  if (usage.cost_usd !== null) parts.push(`${usage.cost_estimated ? "≥ " : ""}${formatCost(usage.cost_usd)} $`);
  return parts.join(" · ");
}
