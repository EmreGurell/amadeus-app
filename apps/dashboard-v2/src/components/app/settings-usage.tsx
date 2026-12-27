// Adapted from Orca (https://github.com/stablyai/orca), MIT License, Copyright (c) 2026 Lovecast Inc.
import { useCallback, useEffect, useMemo, useState } from "react";
import { useVisiblePoll } from "@/hooks/use-visible-poll";
import { SETTINGS_BUTTON, SettingNote, SettingsCard, SettingsPage, SettingsSection } from "@/components/app/settings-controls";
import { AccountUsageWindows } from "@/components/app/sidebar-footer/provider-usage";
import { formatQuotaTime, type ProviderUsageAccount } from "@/lib/provider-usage";
import { Download } from "@/components/icons";
import { ProviderLogo } from "@/components/app/settings-accounts";
import { apiJson, apiJsonWithTimeout, type Provider } from "@/lib/api";
import InsightCards, {
  AllocationCard,
  CompareCard,
  Entity,
  Mono,
  TrendCard,
  type AllocationSegment,
  type CompareSeries,
  type InsightPage,
  type TrendMetric,
} from "@/components/beautiful-ui/insight-cards";
import { BeautifulUI } from "@/components/beautiful-ui/scope";
import { locale, t } from "@amadeus/chat-core/i18n";

const REFRESH_INTERVAL_MS = 60_000;
const REQUEST_TIMEOUT_MS = 8_000;
const UNKNOWN = t("bilinmiyor");
const CHART_COLORS = ["var(--warning)", "var(--error)", "var(--added)", "var(--brand-openrouter)", "var(--muted-foreground)"];

export interface UsageAccount extends ProviderUsageAccount {
  id: string;
  brand: string;
  active: boolean;
  in_cooldown: boolean;
  cooldown_until: string | null;
  cooldown_kind: string | null;
  attempt_count: number;
  input_tokens: number;
  output_tokens: number;
  cost_usd: number | null;
  cost_complete: boolean;
  last_attempt_at: string | null;
  provider_quota_known: boolean;
}

interface AccountsUsage {
  date: string;
  accounts: UsageAccount[];
}

export interface ReceiptAttempt {
  timestamp: string;
  account_id: string;
  brand: string;
  model: string;
  result: "success" | "rate_limited" | "error";
  input_tokens: number;
  output_tokens: number;
  cost_usd: number | null;
}

interface ReceiptsTodayAttempts {
  attempts: ReceiptAttempt[];
  truncated: boolean;
}

export interface ReceiptChartPoint {
  timestamp: number;
  costs: Record<string, number | null>;
}

interface ReceiptAccountTotal {
  id: string;
  brand: string;
  costUsd: number;
  partial: boolean;
}

interface ProviderList {
  providers: Provider[];
}

type LimitStatus = { label: string; color: string };

export function usageLimitStatus(account: UsageAccount): LimitStatus {
  if (account.in_cooldown) return { label: "cooldown", color: "text-warning" };
  if (account.attempt_count === 0) return { label: t("bugün çağrı yok"), color: "text-muted-foreground" };
  return { label: UNKNOWN, color: "text-muted-foreground" };
}

export function formatTokenCount(value: number): string {
  if (value < 1_000) return String(value);
  return `${new Intl.NumberFormat(locale(), { maximumFractionDigits: 1 }).format(value / 1_000)}K`;
}

function formatClock(value: string | Date | null): string {
  if (!value) return "—";
  const date = value instanceof Date ? value : new Date(value);
  if (!Number.isFinite(date.getTime())) return "—";
  return new Intl.DateTimeFormat(locale(), { hour: "2-digit", minute: "2-digit" }).format(date);
}

function money(value: number): string {
  // Cents are enough; an amount below one cent still says it is not nothing.
  if (value > 0 && value < 0.01) return "<$0,01";
  return `$${value.toLocaleString(locale(), { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

function safeAccountName(account: UsageAccount, providers: Provider[], accounts: UsageAccount[]): string {
  return safeAccountIdentity(account.id, account.brand, providers, accounts);
}

function safeAccountIdentity(
  accountId: string,
  brand: string,
  providers: Provider[],
  accounts: UsageAccount[],
  attempts: ReceiptAttempt[] = [],
): string {
  const provider = providers.find((item) => item.id === brand);
  // The app's own ids are "claude-1", "codex-2"; an id the person chose is shown as it is.
  const own = /^([a-z]+)-(\d+)$/.exec(accountId);
  if (own && own[1] === brand) return t("{providerLabel} hesabı {value}", { providerLabel: provider?.label ?? brand, value: own[2] });
  if (!accountId.includes("@")) return accountId;
  const configuredIds = accounts.filter((item) => item.brand === brand).map((item) => item.id);
  const attemptIds = attempts.filter((item) => item.brand === brand).map((item) => item.account_id);
  const ids = [...new Set([...configuredIds, ...attemptIds])];
  const ordinal = ids.indexOf(accountId) + 1;
  return t("{providerLabel} hesabı {part}", { providerLabel: provider?.label ?? brand, part: ordinal > 0 ? ordinal : 1 });
}

function sortAttemptsByTime(attempts: ReceiptAttempt[], direction: "asc" | "desc"): ReceiptAttempt[] {
  const sign = direction === "asc" ? 1 : -1;
  return attempts.map((attempt, index) => ({ attempt, index }))
    .sort((left, right) => {
      const timeOrder = (Date.parse(left.attempt.timestamp) - Date.parse(right.attempt.timestamp)) * sign;
      return Number.isNaN(timeOrder) || timeOrder === 0 ? left.index - right.index : timeOrder;
    })
    .map(({ attempt }) => attempt);
}

export function cumulativeReceiptChartPoints(attempts: ReceiptAttempt[]): ReceiptChartPoint[] {
  const costs: Record<string, number> = {};
  const orderedAttempts = sortAttemptsByTime(attempts, "asc");
  orderedAttempts.forEach((attempt) => { costs[attempt.account_id] = 0; });
  return orderedAttempts.flatMap((attempt) => {
    const timestamp = Date.parse(attempt.timestamp);
    if (!Number.isFinite(timestamp)) return [];
    costs[attempt.account_id] ??= 0;
    if (attempt.cost_usd !== null) costs[attempt.account_id] += attempt.cost_usd;
    return [{ timestamp, costs: { ...costs } }];
  });
}

function summarizeReceiptAttempts(attempts: ReceiptAttempt[]): ReceiptAccountTotal[] {
  const totals = new Map<string, ReceiptAccountTotal>();
  for (const attempt of sortAttemptsByTime(attempts, "asc")) {
    const total = totals.get(attempt.account_id) ?? {
      id: attempt.account_id,
      brand: attempt.brand,
      costUsd: 0,
      partial: false,
    };
    if (attempt.cost_usd === null) total.partial = true;
    else total.costUsd += attempt.cost_usd;
    totals.set(attempt.account_id, total);
  }
  return [...totals.values()];
}

function csvCell(value: string): string {
  const safe = /^[=+\-@\t\r]/.test(value) ? `'${value}` : value;
  return `"${safe.replaceAll('"', '""')}"`;
}

export function buildUsageCsv(attempts: ReceiptAttempt[], providers: Provider[] = [], accounts: UsageAccount[] = []): string {
  const rows = [t("Saat,Hesap,Model,Token,Maliyet")];
  for (const attempt of sortAttemptsByTime(attempts, "desc")) {
    const timestamp = formatClock(attempt.timestamp);
    const accountName = safeAccountIdentity(attempt.account_id, attempt.brand, providers, accounts, attempts);
    const tokens = `${formatTokenCount(attempt.input_tokens)}↓ / ${formatTokenCount(attempt.output_tokens)}↑`;
    const model = attempt.model.trim() || "—";
    const cost = attempt.cost_usd === null ? t("kısmi") : money(attempt.cost_usd);
    rows.push([timestamp, accountName, model, tokens, cost].map(csvCell).join(","));
  }
  return rows.join("\n");
}

function accountColor(index: number): string {
  return CHART_COLORS[index % CHART_COLORS.length];
}

// The chart's time axis: evenly spaced samples from the first to the last receipt (the Insight Cards chart spaces its
// points evenly); a lone receipt spans one minute so it still draws a line.
const CHART_SAMPLES = 48;

export function chartSampleTimes(points: ReceiptChartPoint[]): number[] {
  if (points.length === 0) return [];
  const first = points[0]!.timestamp;
  const last = Math.max(points[points.length - 1]!.timestamp, first + 60_000);
  return Array.from({ length: CHART_SAMPLES }, (_, index) => first + ((last - first) * index) / (CHART_SAMPLES - 1));
}

// An account's cumulative spend at each sample time: the latest receipt at or before it.
export function cumulativeAt(points: ReceiptChartPoint[], accountId: string, times: number[]): number[] {
  let cursor = -1;
  return times.map((time) => {
    while (cursor + 1 < points.length && points[cursor + 1]!.timestamp <= time) cursor += 1;
    return cursor < 0 ? 0 : points[cursor]!.costs[accountId] ?? 0;
  });
}

interface HourBucket { time: number; tokens: number; input: number; output: number; cost: number }

// Tokens and spend per clock hour, from the first receipt's hour to the last one's (empty hours count as zero).
export function hourlyUsage(attempts: ReceiptAttempt[]): HourBucket[] {
  const hours = new Map<number, HourBucket>();
  for (const attempt of attempts) {
    const timestamp = Date.parse(attempt.timestamp);
    if (!Number.isFinite(timestamp)) continue;
    const hour = new Date(timestamp);
    hour.setMinutes(0, 0, 0);
    const bucket = hours.get(hour.getTime()) ?? { time: hour.getTime(), tokens: 0, input: 0, output: 0, cost: 0 };
    bucket.input += attempt.input_tokens;
    bucket.output += attempt.output_tokens;
    bucket.tokens += attempt.input_tokens + attempt.output_tokens;
    bucket.cost += attempt.cost_usd ?? 0;
    hours.set(bucket.time, bucket);
  }
  if (hours.size === 0) return [];
  const times = [...hours.keys()];
  const buckets: HourBucket[] = [];
  for (let time = Math.min(...times); time <= Math.max(...times); time += 3_600_000) {
    buckets.push(hours.get(time) ?? { time, tokens: 0, input: 0, output: 0, cost: 0 });
  }
  return buckets;
}

function shareText(part: number, whole: number): string {
  return t("%{percent}", { percent: (whole > 0 ? (part / whole) * 100 : 0).toLocaleString(locale(), { maximumFractionDigits: 0 }) });
}

function hourLabel(time: number): string {
  return formatClock(new Date(time));
}

// Account logos are app components: their fills read the app surface, not the Beautiful UI one.
function AccountLogo({ provider }: { provider?: Provider }) {
  return provider ? <span className="bui-app-slot inline-flex shrink-0"><ProviderLogo provider={provider} size={14} /></span> : null;
}

interface UsageInsightsInput {
  attempts: ReceiptAttempt[];
  truncated: boolean;
  usageAccounts: UsageAccount[];
  providers: Provider[];
  points: ReceiptChartPoint[];
  selectedAccount: string;
  onSelectedAccountChange: (accountId: string) => void;
}

// Why the day's spend is partial, as one sentence ending in "(kısmi)"; empty when every listed receipt has a cost and
// the list is whole. Accounts with no known cost are counted, since the distribution cannot show them.
export function usagePartialNote(attempts: ReceiptAttempt[], truncated: boolean): string {
  const unknownAccounts = new Set(attempts.map((attempt) => attempt.account_id));
  attempts.forEach((attempt) => { if (attempt.cost_usd !== null) unknownAccounts.delete(attempt.account_id); });
  const notes: string[] = [];
  if (unknownAccounts.size > 0) notes.push(t("{unknownAccountsSize} hesabın maliyeti bilinmiyor", { unknownAccountsSize: unknownAccounts.size }));
  if (attempts.some((attempt) => attempt.cost_usd === null && !unknownAccounts.has(attempt.account_id))) {
    notes.push(notes.length > 0 ? t("diğer hesaplarda da bazı denemelerin maliyeti bilinmiyor") : t("bazı denemelerin maliyeti bilinmiyor"));
  }
  if (truncated) notes.push(t("günün önceki denemelerinden bazıları listede yer almıyor"));
  if (notes.length === 0) return "";
  const sentence = notes.join("; ");
  return t("{sentence}{sentence2} (kısmi).", { sentence: sentence.charAt(0).toLocaleUpperCase(locale()), sentence2: sentence.slice(1) });
}

function usageInsightPages({ attempts, truncated, usageAccounts, providers, points, selectedAccount, onSelectedAccountChange, accounts, total }: UsageInsightsInput & {
  accounts: ReceiptAccountTotal[];
  total: { amount: number; partial: boolean };
}): InsightPage[] {
  const name = (account: ReceiptAccountTotal) => safeAccountIdentity(account.id, account.brand, providers, usageAccounts, attempts);
  const amount = (value: number, partial: boolean) => `${money(value)}${partial ? t(" (kısmi)") : ""}`;
  const color = (account: ReceiptAccountTotal) => accountColor(accounts.indexOf(account));
  const ranked = [...accounts].sort((left, right) => right.costUsd - left.costUsd);
  const top = ranked[0]!;
  const pages: InsightPage[] = [];
  // With partial data a sentence speaks of the known spend, and says why it is partial.
  const partial = total.partial;
  const partialText = usagePartialNote(attempts, truncated);
  const partialNote = partialText ? ` ${partialText}` : "";

  // 1. Comparison: the two biggest spenders (or the chosen account), cumulative.
  const shown = selectedAccount === "all" ? ranked.slice(0, 2) : accounts.filter((account) => account.id === selectedAccount);
  const times = chartSampleTimes(points);
  const series: CompareSeries[] = shown.map((account) => ({
    id: account.id, name: name(account), values: cumulativeAt(points, account.id, times),
    total: amount(account.costUsd, account.partial),
    sub: total.amount > 0 ? `${partial ? t("bilinen harcamanın") : t("toplamın")} ${shareText(account.costUsd, total.amount)}` : undefined,
    color: color(account),
  }));
  pages.push({
    key: "compare",
    prose: total.amount <= 0 ? <>{t("Bugünkü kayıtlarda {part}maliyet görünmüyor.{partialNote}", { part: partial ? t("bilinen ") : "", partialNote })}</>
      : partial ? <>{t("Bilinen harcamada en büyük pay")}{" "}<Entity name={name(top)} color={color(top)} />{" "}{t("hesabında:")}{" "}
        <Mono>{amount(top.costUsd, top.partial)}</Mono>{t("; bilinen harcamadaki payı")}{" "}
        <span className="font-medium text-ink">{shareText(top.costUsd, total.amount)}</span>.{partialNote}</>
      : accounts.length === 1 ? <>{t("Bugün yalnız")}{" "}<Entity name={name(top)} color={color(top)} />{" "}{t("harcama yaptı:")}{" "}
        <Mono>{amount(top.costUsd, top.partial)}</Mono>.</>
      : <>{t("Bugün en çok harcayan hesap")}{" "}<Entity name={name(top)} color={color(top)} />:{" "}
        <Mono>{amount(top.costUsd, top.partial)}</Mono>{t("; toplam harcamadaki payı")}{" "}
        <span className="font-medium text-ink">{shareText(top.costUsd, total.amount)}</span>.</>,
    content: <CompareCard series={series} times={times} formatValue={money} formatTime={hourLabel}
      chartLabel={t("Hesap başına kümülatif harcama grafiği")}
      caption={t("Gün boyunca toplam · {clock}–{clock2}", { clock: formatClock(new Date(times[0]!)), clock2: formatClock(new Date(points[points.length - 1]?.timestamp ?? times[0]!)) })}
      control={<select aria-label={t("Grafik hesabı")} value={selectedAccount} onChange={(event) => onSelectedAccountChange(event.target.value)}
        className="max-w-[160px] rounded-full bg-field px-2 py-0.5 text-[12px] font-medium text-ink-2 outline-none focus-visible:ring-1 focus-visible:ring-accent">
        <option value="all">{t("En çok harcayan iki hesap")}</option>
        {accounts.map((account) => <option key={account.id} value={account.id}>{name(account)}</option>)}
      </select>} />,
  });

  // 2. Distribution: each account's share of the day's spend (the former legend), when anything was spent.
  const spenders = ranked.filter((account) => account.costUsd > 0);
  if (total.amount > 0 && spenders.length > 0) {
    const segments: AllocationSegment[] = spenders.map((account) => {
      const own = attempts.filter((attempt) => attempt.account_id === account.id);
      const tokens = own.reduce((sum, attempt) => sum + attempt.input_tokens + attempt.output_tokens, 0);
      return {
        id: account.id, label: name(account), pct: Math.round((account.costUsd / total.amount) * 1000) / 10,
        amount: amount(account.costUsd, account.partial), color: color(account),
        leading: <AccountLogo provider={providers.find((provider) => provider.id === account.brand)} />,
        detail: t("{label} · {ownLength} deneme · {tokenCount} token", { label: providers.find((provider) => provider.id === account.brand)?.label ?? account.brand, ownLength: own.length, tokenCount: formatTokenCount(tokens) }),
      };
    });
    pages.push({
      key: "allocation",
      prose: spenders.length === 1
        ? <>{t("{part} tamamı", { part: partial ? t("Bilinen harcamanın") : t("Bugünkü harcamanın") })}{" "}<Entity name={name(spenders[0]!)} color={color(spenders[0]!)} />{" "}{t("hesabında.{partialNote}", { partialNote })}</>
        : <>{t("{part} {spendersLength} hesaba dağıldı; en büyük pay", { part: partial ? t("Bilinen harcama") : t("Harcama"), spendersLength: spenders.length })}{" "}<Entity name={name(top)} color={color(top)} />:{" "}
          <span className="font-medium text-ink">{shareText(top.costUsd, total.amount)}</span>.{partialNote}</>,
      content: <AllocationCard segments={segments}
        groupLabel={partial ? t("Hesaplara göre bilinen harcama payları") : t("Hesaplara göre harcama payları")}
        title={(segment) => partial ? t("{segmentLabel} · bilinen harcamadaki payı", { segmentLabel: segment.label }) : t("{segmentLabel} payı", { segmentLabel: segment.label })} />,
    });
  }

  // 3. Hourly usage: only with tokens spread over at least two hours (one hour is a single point, not a trend).
  const hours = hourlyUsage(attempts);
  const totalTokens = hours.reduce((sum, hour) => sum + hour.tokens, 0);
  if (hours.length >= 2 && totalTokens > 0) {
    const busiest = hours.reduce((best, hour) => hour.tokens > best.tokens ? hour : best, hours[0]!);
    const costliest = hours.reduce((best, hour) => hour.cost > best.cost ? hour : best, hours[0]!);
    const input = hours.reduce((sum, hour) => sum + hour.input, 0);
    const output = hours.reduce((sum, hour) => sum + hour.output, 0);
    const metrics: TrendMetric[] = [
      { key: "tokens", label: t("Token"), values: hours.map((hour) => hour.tokens), format: (value) => t("{tokenCount} token", { tokenCount: formatTokenCount(Math.round(value)) }),
        caption: t("En yoğun saat {time}", { time: hourLabel(busiest.time) }), total: t("{tokenCount} token{part}", { tokenCount: formatTokenCount(totalTokens), part: truncated ? t(" (kısmi)") : "" }),
        sub: `${formatTokenCount(input)}↓ / ${formatTokenCount(output)}↑`, note: t("bugün") },
      { key: "cost", label: t("Harcama"), values: hours.map((hour) => hour.cost), format: money,
        caption: `${partial ? t("Bilinen harcamada en yüksek saat") : t("En çok harcanan saat")} ${hourLabel(costliest.time)}`,
        total: amount(total.amount, total.partial), note: t("bugün") },
    ];
    // Tokens are counted on every listed receipt, cost or not; only a cut list leaves some out.
    pages.push({
      key: "hourly",
      prose: <>{truncated ? t("Listedeki kayıtlarda") : t("Bugün")} <span className="font-medium text-ink">{t("{tokenCount} token", { tokenCount: formatTokenCount(totalTokens) })}</span>{" "}{t("işlendi; en yoğun saat")}{" "}
        <span className="font-medium text-ink">{hourLabel(busiest.time)}</span>{" "}{t("({tokens} token).{part}", { tokens: formatTokenCount(busiest.tokens), part: truncated ? ` ${usagePartialNote([], true)}` : "" })}</>,
      content: <TrendCard title={t("Saatlik kullanım")} badge={t("Bugün")} metrics={metrics} times={hours.map((hour) => hour.time)}
        formatTime={hourLabel} color="var(--tint)" chartLabel={t("Saatlik kullanım grafiği")} />,
    });
  }
  return pages;
}

function UsageInsights(input: UsageInsightsInput) {
  const { attempts, truncated } = input;
  const accounts = useMemo(() => summarizeReceiptAttempts(attempts).map((account) => ({
    ...account,
    partial: account.partial || truncated,
  })), [attempts, truncated]);
  const total = accounts.reduce((summary, account) => ({
    amount: summary.amount + account.costUsd,
    partial: summary.partial || account.partial,
  }), { amount: 0, partial: false });
  return (
    <section aria-labelledby="usage-spend-heading" className="mt-8 rounded-xl border border-settings-row-divider bg-settings-strip px-4 pb-4 pt-3.5">
      <div className="flex items-start justify-between gap-3">
        <div><h2 className="text-[14px] font-semibold leading-5 text-foreground" id="usage-spend-heading">{t("Bugünkü harcama")}</h2><p className="text-[12px] leading-4 text-muted-foreground">{t("Hesap hesap")}</p></div>
        {accounts.length > 0 && <span className="shrink-0 text-[12px] text-muted-foreground">{t("Toplam")}{" "}<strong className="font-mono font-medium tabular-nums text-foreground">{money(total.amount)}{total.partial ? t(" (kısmi)") : ""}</strong></span>}
      </div>
      {accounts.length === 0 ? <p className="py-8 text-center text-[12px] text-muted-foreground">{t("Bugün henüz kullanım yok.")}</p>
        : <BeautifulUI className="mt-3"><InsightCards pages={usageInsightPages({ ...input, accounts, total })} /></BeautifulUI>}
    </section>
  );
}

function LimitRow({ account, accounts, providers }: { account: UsageAccount; accounts: UsageAccount[]; providers: Provider[] }) {
  const provider = providers.find((item) => item.id === account.brand);
  return <div className="space-y-2.5 px-4 py-3.5 text-[12px]">
    <div className="flex items-center gap-2">
      {provider && <ProviderLogo provider={provider} size={16} />}
      <span className="font-medium">{safeAccountName(account, providers, accounts)}</span>
      <span className="text-muted-foreground">{account.active ? t("Kullanılıyor") : t("Yedekte")}{account.in_cooldown ? t(" · bekletiliyor") : ""}</span>
    </div>
    <AccountUsageWindows account={account} />
    <p className="text-[12px] text-muted-foreground">{t("Son güncelleme:")}{" "}<time dateTime={account.quota_updated_at ?? undefined}>{formatQuotaTime(account.quota_updated_at)}</time></p>
  </div>;
}

function exportUsageCsv(attempts: ReceiptAttempt[], providers: Provider[], accounts: UsageAccount[], date: string): void {
  const blob = new Blob(["\uFEFF", buildUsageCsv(attempts, providers, accounts)], { type: "text/csv;charset=utf-8" });
  const url = URL.createObjectURL(blob);
  const link = document.createElement("a");
  link.href = url;
  link.download = `amadeus-kullanim-${date}.csv`;
  document.body.append(link);
  link.click();
  link.remove();
  window.setTimeout(() => URL.revokeObjectURL(url), 0);
}

function UsageFilters({ onExport, disabled }: { onExport: () => void; disabled: boolean }) {
  return (
    <div className="mt-8 flex flex-wrap items-center justify-between gap-2">
      <h2 className="text-[14px] font-semibold leading-5 text-foreground">{t("Bugünkü denemeler")}</h2>
      <button className={SETTINGS_BUTTON} disabled={disabled} onClick={onExport} type="button"><Download aria-hidden="true" className="size-3" />{t("CSV dışa aktar")}</button>
    </div>
  );
}

function useProviderCatalog(): Provider[] {
  const [providers, setProviders] = useState<Provider[]>([]);
  useEffect(() => {
    let active = true;
    void apiJson<ProviderList>("backend", "GET", "/accounts/providers").then((result) => {
      if (active) setProviders(result.providers ?? []);
    }).catch(() => {
      if (active) setProviders([]);
    });
    return () => { active = false; };
  }, []);
  return providers;
}

function useUsagePolling(refresh: (signal: AbortSignal) => Promise<void>, onRetry: () => void): () => void {
  const { refresh: poll } = useVisiblePoll(refresh, REFRESH_INTERVAL_MS);
  return useCallback(() => { onRetry(); poll(); }, [onRetry, poll]);
}

interface UsageData {
  usage: AccountsUsage | null;
  receipts: ReceiptsTodayAttempts | null;
  updatedAt: Date | null;
  loading: boolean;
  failed: boolean;
  providers: Provider[];
  retry: () => void;
}

function useUsageData(): UsageData {
  const [usage, setUsage] = useState<AccountsUsage | null>(null);
  const [receipts, setReceipts] = useState<ReceiptsTodayAttempts | null>(null);
  const [updatedAt, setUpdatedAt] = useState<Date | null>(null);
  const [loading, setLoading] = useState(true);
  const [failed, setFailed] = useState(false);
  const providers = useProviderCatalog();
  const refresh = useCallback(async (signal: AbortSignal) => {
    try {
      const [nextUsage, nextReceipts] = await Promise.all([
        apiJsonWithTimeout<AccountsUsage>("backend", "GET", "/accounts/usage", undefined, REQUEST_TIMEOUT_MS, signal),
        apiJsonWithTimeout<ReceiptsTodayAttempts>("backend", "GET", "/receipts/today/attempts", undefined, REQUEST_TIMEOUT_MS, signal),
      ]);
      if (signal.aborted) return;
      const capturedAt = Date.now();
      setUsage(nextUsage);
      setReceipts(nextReceipts);
      setUpdatedAt(new Date(capturedAt));
      setFailed(false);
    } catch {
      if (!signal.aborted) setFailed(true);
    } finally {
      if (!signal.aborted) setLoading(false);
    }
  }, []);
  const markRetrying = useCallback(() => setLoading(true), []);
  const retry = useUsagePolling(refresh, markRetrying);
  return { usage, receipts, updatedAt, loading, failed, providers, retry };
}

function UsageLimits({ data }: { data: UsageData }) {
  const accounts = data.usage?.accounts ?? [];
  return (
    <SettingsSection bare headingId="usage-limits-heading" title={t("Hesap limitleri")} description={t("Yüzdeler sağlayıcının kullanım pencerelerinden alınır.")}
      action={<span className="shrink-0 text-[12px] text-muted-foreground">{t("Son güncelleme: {updatedAt}", { updatedAt: formatClock(data.updatedAt) })}</span>}>
      <SettingsCard>
        {data.loading && !data.usage && <SettingNote>{t("Kullanım yükleniyor…")}</SettingNote>}
        {data.failed && !data.usage && <p className="px-4 py-3 text-[12px] text-error-soft" role="alert">{t("Kullanım alınamadı.")}{" "}<button className="ml-1 underline" onClick={data.retry} type="button">{t("Tekrar dene")}</button></p>}
        {!data.loading && !data.failed && data.usage?.accounts.length === 0 && <SettingNote>{t("Kayıtlı hesap yok.")}</SettingNote>}
        {accounts.map((account) => <LimitRow account={account} accounts={accounts} key={account.id} providers={data.providers} />)}
      </SettingsCard>
    </SettingsSection>
  );
}

function UsageTable({ data }: { data: UsageData }) {
  const attempts = sortAttemptsByTime(data.receipts?.attempts ?? [], "desc");
  const accounts = data.usage?.accounts ?? [];
  return (
    <div className="mt-2 overflow-x-auto">
      <table aria-label={t("Denemeler")} className="w-full min-w-[540px] border-collapse text-left">
        <thead><tr className="h-8 border-b border-settings-row-divider text-[12px] text-muted-foreground"><th className="w-[70px] font-normal">{t("Saat")}</th><th className="font-normal">{t("Hesap")}</th><th className="font-normal">{t("Model")}</th><th className="text-right font-normal">{t("Giden / gelen token")}</th><th className="w-[94px] text-right font-normal">{t("Maliyet")}</th></tr></thead>
        <tbody>{attempts.map((attempt, index) => <UsageTableRow attempt={attempt} attempts={data.receipts?.attempts ?? []} accounts={accounts} key={`${attempt.timestamp}-${attempt.account_id}-${index}`} providers={data.providers} />)}</tbody>
      </table>
      {data.receipts?.truncated && <p className="mt-2 text-[12px] leading-4 text-muted-foreground">{t("Günün önceki denemelerinden bazıları listede yer almıyor.")}</p>}
      {!data.loading && data.receipts?.attempts.length === 0 && <p className="py-4 text-center text-[12px] text-muted-foreground">{t("Bugün henüz kullanım yok.")}</p>}
      {!data.loading && !data.receipts && data.failed && <p className="py-4 text-center text-[12px] text-muted-foreground">{t("Tablo yüklenemedi.")}</p>}
    </div>
  );
}

function UsageTableRow({ attempt, attempts, accounts, providers }: { attempt: ReceiptAttempt; attempts: ReceiptAttempt[]; accounts: UsageAccount[]; providers: Provider[] }) {
  const failed = attempt.result !== "success";
  const cost = attempt.cost_usd === null ? t("kısmi") : money(attempt.cost_usd);
  return (
    <tr aria-label={failed ? t("Başarısız deneme") : t("Başarılı deneme")} className={`h-9 border-b border-settings-row-divider text-[12px] last:border-b-0 ${failed ? "text-muted-foreground" : "text-foreground"}`} data-result={attempt.result}>
      <td className="font-mono tabular-nums text-muted-foreground">{formatClock(attempt.timestamp)}</td>
      <td className="max-w-[160px] truncate">{safeAccountIdentity(attempt.account_id, attempt.brand, providers, accounts, attempts)}</td>
      <td className="text-muted-foreground">{attempt.model.trim() || "—"}</td>
      <td className="text-right font-mono tabular-nums text-muted-foreground">{formatTokenCount(attempt.input_tokens)} / {formatTokenCount(attempt.output_tokens)}</td>
      <td className="text-right font-mono tabular-nums">{cost}</td>
    </tr>
  );
}

export function SettingsUsage() {
  const data = useUsageData();
  const [selectedAccount, setSelectedAccount] = useState("all");
  const attempts = data.receipts?.attempts ?? [];
  const activeAccount = selectedAccount !== "all" && attempts.some((attempt) => attempt.account_id === selectedAccount)
    ? selectedAccount
    : "all";
  const chartPoints = useMemo(() => cumulativeReceiptChartPoints(attempts), [attempts]);
  const exportCsv = () => {
    if (data.receipts && data.usage) exportUsageCsv(attempts, data.providers, data.usage.accounts, data.usage.date);
  };

  return (
    <SettingsPage title={t("Kullanım")} description={t("Hesaplarının ne kadar dolduğu ve bugün ne kullandığın.")}>
      <UsageLimits data={data} />
      {data.failed && data.usage && <p className="mt-3 text-[12px] text-error-soft" role="status">{t("Kullanım yenilenemedi; son alınan veriler gösteriliyor.")}</p>}
      {data.receipts && <UsageInsights attempts={attempts} truncated={data.receipts.truncated} onSelectedAccountChange={setSelectedAccount} points={chartPoints} providers={data.providers} selectedAccount={activeAccount} usageAccounts={data.usage?.accounts ?? []} />}
      <UsageFilters disabled={!data.receipts || attempts.length === 0 || !data.usage} onExport={exportCsv} />
      <UsageTable data={data} />
    </SettingsPage>
  );
}
