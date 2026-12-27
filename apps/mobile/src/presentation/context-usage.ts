// Desktop: lib/context-usage.ts:4-23. Never estimate context from token usage or model catalogs.
export type ContextLevel = 'ok' | 'warn' | 'high';
export interface ContextUsage { tokens: number; window: number; percent: number; level: ContextLevel }

export const CONTEXT_WARN_PERCENT = 75;
export const CONTEXT_HIGH_PERCENT = 90;
const count = (value: unknown): value is number => typeof value === 'number' && Number.isInteger(value) && value >= 0;

export function contextUsageOf(report: { contextTokens?: unknown; contextWindow?: unknown } | undefined): ContextUsage | null {
  if (!report || !count(report.contextTokens) || !count(report.contextWindow)) return null;
  const { contextTokens: tokens, contextWindow: window } = report;
  if (window === 0 || tokens > window) return null;
  const percent = Math.round((tokens / window) * 100);
  return { tokens, window, percent, level: percent >= CONTEXT_HIGH_PERCENT ? 'high' : percent >= CONTEXT_WARN_PERCENT ? 'warn' : 'ok' };
}

// Desktop: components/app/context-gauge.tsx:18.
export function contextUsageLabel(usage: ContextUsage): string {
  return usage.level === 'ok' ? `Bağlam %${usage.percent}` : `Bağlam doluyor · %${usage.percent}`;
}

export function formatContextTokens(value: number): string {
  if (value < 1_000) return String(value);
  return `${new Intl.NumberFormat('tr-TR', { maximumFractionDigits: 1 }).format(value / 1_000)}K`;
}
