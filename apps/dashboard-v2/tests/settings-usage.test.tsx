import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SettingsUsage, buildUsageCsv, chartSampleTimes, cumulativeAt, cumulativeReceiptChartPoints, hourlyUsage, usageLimitStatus, usagePartialNote, type ReceiptAttempt, type UsageAccount } from "@/components/app/settings-usage";
import type { Provider } from "@/lib/api";

const mocks = vi.hoisted(() => ({ apiJson: vi.fn(), apiJsonWithTimeout: vi.fn(), chartMounts: 0 }));

vi.mock("@/lib/api", () => ({ apiJson: mocks.apiJson, apiJsonWithTimeout: mocks.apiJsonWithTimeout }));
// The chart library draws on a canvas jsdom does not have; the stand-in records what it was given, counts its mounts
// (the real chart keeps the data it was first paused with) and draws the per-line toggles the real one adds.
vi.mock("liveline", async () => {
  const { useState } = await import("react");
  type Point = { time: number; value: number };
  return {
    Liveline: ({ theme, series, data, badge, formatTime }: { theme?: string; series?: Array<{ id: string; data: Point[] }>;
      data: Point[]; badge?: boolean; formatTime?: (seconds: number) => string }) => {
      useState(() => { mocks.chartMounts += 1; return null; });
      const points = series?.[0]?.data ?? data;
      return <>
        <canvas data-liveline="" data-theme={theme} data-series={series?.map((entry) => entry.id).join(",") ?? ""}
          data-points={points.length} data-values={points.map((point) => point.value).join(",")}
          data-badge={String(badge)} data-span={points.length > 1 ? points.at(-1)!.time - points[0]!.time : 0}
          data-labels={formatTime && points.length > 0 ? `${formatTime(points[0]!.time)}–${formatTime(points.at(-1)!.time)}` : ""} />
        {(series?.length ?? 0) > 1 && series!.map((entry) => <button key={entry.id} type="button" />)}
      </>;
    },
  };
});
vi.mock("@/components/app/settings-accounts", () => ({
  ProviderLogo: ({ provider }: { provider: { label: string } }) => <span aria-hidden="true">{provider.label}</span>,
}));

const providers: Provider[] = [
  { id: "claude", label: "Claude", unit: "", kind: "cloud_cli", logo_id: "claude" },
  { id: "codex", label: "Codex", unit: "", kind: "cloud_cli", logo_id: "openai" },
];

function account(overrides: Partial<UsageAccount> = {}): UsageAccount {
  return {
    id: "claude-1", brand: "claude", active: true, in_cooldown: false, cooldown_until: null,
    cooldown_kind: null, attempt_count: 2, input_tokens: 12_400, output_tokens: 1_100,
    cost_usd: 0.31, cost_complete: true, last_attempt_at: "2026-10-07T12:12:00.000Z",
    provider_quota_known: false, ...overrides,
  };
}

const usage = { date: "2026-10-07", accounts: [account(), account({
  id: "codex@invalid.test", brand: "codex", active: false, attempt_count: 0,
  input_tokens: 0, output_tokens: 0, cost_usd: null, cost_complete: true, last_attempt_at: null,
})] };
const attempts: ReceiptAttempt[] = [
  { timestamp: "2026-10-07T15:10:00.000Z", account_id: "claude-1", brand: "claude", model: "opus", result: "success", input_tokens: 12_400, output_tokens: 1_100, cost_usd: 0.31 },
  { timestamp: "2026-10-07T15:18:00.000Z", account_id: "codex@invalid.test", brand: "codex", model: "", result: "error", input_tokens: 0, output_tokens: 0, cost_usd: null },
  { timestamp: "2026-10-07T15:24:00.000Z", account_id: "claude-1", brand: "claude", model: "sonnet", result: "success", input_tokens: 3_000, output_tokens: 500, cost_usd: 0.09 },
];
const receiptAttempts = { attempts, truncated: false };

describe("settings usage", () => {
  let root: Root | undefined;
  let container: HTMLDivElement;

  beforeEach(() => {
    mocks.apiJson.mockReset().mockResolvedValue({ providers });
    mocks.apiJsonWithTimeout.mockReset().mockImplementation((_service: string, _method: string, path: string) => (
      Promise.resolve(path === "/accounts/usage" ? usage : receiptAttempts)
    ));
    container = document.createElement("div");
    document.body.appendChild(container);
    root = createRoot(container);
    globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  });

  afterEach(async () => {
    if (root) await act(async () => root?.unmount());
    root = undefined;
    document.body.innerHTML = "";
    delete document.documentElement.dataset.reducedMotion;
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("renders real quota windows, reset times and stale state without exposing account identities", async () => {
    const realUsage = { ...usage, accounts: [account({
      id: ["synthetic", "example.invalid"].join("@"),
      provider_quota_known: true,
      windows: [
        { kind: "five_hour", percent_used: 42, resets_at: "2026-10-20T12:00:00Z" },
        { kind: "weekly", percent_used: 73, resets_at: "2026-10-25T12:00:00Z" },
        { kind: "weekly_model", label: "Sonnet", percent_used: 19, resets_at: null },
      ], quota_state: "ok", stale: true, quota_updated_at: "2026-10-19T12:00:00Z",
    })] };
    mocks.apiJsonWithTimeout.mockImplementation((_service: string, _method: string, path: string) =>
      Promise.resolve(path === "/accounts/usage" ? realUsage : receiptAttempts));
    await act(async () => { root?.render(<SettingsUsage />); });
    const limits = container.querySelector('[aria-labelledby="usage-limits-heading"]')!;
    expect(limits.textContent?.includes("%42")).toBe(true);
    expect(limits.textContent?.includes("%73")).toBe(true);
    expect(limits.textContent?.includes("Sonnet")).toBe(true);
    expect(limits.querySelector('time[datetime="2026-10-20T12:00:00Z"]')).not.toBeNull();
    expect(limits.textContent?.includes("Eski veri")).toBe(true);
    expect(limits.textContent?.includes("yakında")).toBe(false);
  }, 5000);

  it("polls real limits at 60 seconds and pauses while the window is hidden", async () => {
    vi.useFakeTimers();
    let visibility: DocumentVisibilityState = "visible";
    vi.spyOn(document, "visibilityState", "get").mockImplementation(() => visibility);
    await act(async () => root?.render(<SettingsUsage />));
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(59999); });
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(2);
    await act(async () => { await vi.advanceTimersByTimeAsync(1); });
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(4);
    await act(async () => { visibility = "hidden"; document.dispatchEvent(new Event("visibilitychange")); });
    await act(async () => { await vi.advanceTimersByTimeAsync(120000); });
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(4);
    await act(async () => { visibility = "visible"; document.dispatchEvent(new Event("visibilitychange")); });
    expect(mocks.apiJsonWithTimeout).toHaveBeenCalledTimes(6);
  }, 5000);

  it("reports unknown, cooldown, and no-call limit states", () => {
    expect(usageLimitStatus(account()).label).toBe("bilinmiyor");
    expect(usageLimitStatus(account({ in_cooldown: true })).label).toBe("cooldown");
    expect(usageLimitStatus(account({ attempt_count: 0 })).label).toBe("bugün çağrı yok");
  });

  it("renders newest attempt rows, empty models, partial costs, and masked account ids", async () => {
    await act(async () => {
      root?.render(<SettingsUsage />);
      await Promise.resolve();
      await Promise.resolve();
    });
    const rows = container.querySelectorAll<HTMLTableRowElement>('table[aria-label="Denemeler"] tbody tr');
    expect(rows).toHaveLength(3);
    expect(rows[0].textContent).toContain("sonnet");
    expect(rows[1].querySelectorAll("td")[2].textContent).toBe("—");
    expect(rows[1].dataset.result).toBe("error");
    expect(rows[1].getAttribute("aria-label")).toBe("Başarısız deneme");
    expect(rows[1].querySelector("td:last-child")?.textContent).toBe("kısmi");
    expect(container.textContent).toContain("Toplam $0,40 (kısmi)");
    expect(container.textContent).toContain("Codex hesabı 1");
    expect(container.textContent).not.toContain("invalid.test");
    expect(container.textContent).toContain(" / 1,1K");
    expect(container.textContent).toContain("$0,40");
  });

  it("builds cumulative chart points from receipt timestamps", () => {
    const points = cumulativeReceiptChartPoints(attempts);

    expect(points.map((point) => point.costs["claude-1"])).toEqual([0.31, 0.31, 0.4]);
    expect(points.map((point) => point.timestamp)).toEqual([
      Date.parse("2026-10-07T15:10:00.000Z"),
      Date.parse("2026-10-07T15:18:00.000Z"),
      Date.parse("2026-10-07T15:24:00.000Z"),
    ]);
  });

  it("exports one masked CSV row per attempt, including partial cost and blank model", () => {
    const csv = buildUsageCsv(attempts, providers, usage.accounts);
    expect(csv.split("\n")).toHaveLength(4);
    expect(csv).toContain("Saat,Hesap,Model,Token,Maliyet");
    expect(csv).toContain('"sonnet"');
    expect(csv).toContain('"—"');
    expect(csv).toContain('"0↓ / 0↑","kısmi"');
    expect(csv).toContain('"12,4K↓ / 1,1K↑"');
    expect(csv).toContain('"$0,31"');
    expect(csv).toContain('"Codex hesabı 1"');
    expect(csv).not.toContain("invalid.test");
  });

  it("shows a note when the gateway truncates the attempt list", async () => {
    mocks.apiJsonWithTimeout.mockImplementation((_service: string, _method: string, path: string) => (
      Promise.resolve(path === "/accounts/usage" ? usage : { ...receiptAttempts, truncated: true })
    ));
    await act(async () => {
      root?.render(<SettingsUsage />);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(container.textContent).toContain("Günün önceki denemelerinden bazıları listede yer almıyor.");
  });

  it("offers no range that does not work yet", async () => {
    await act(async () => {
      root?.render(<SettingsUsage />);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(container.querySelector("[data-range]")).toBeNull();
    expect(container.textContent).not.toMatch(/yakında/i);
  });

  async function renderUsage(receipts: { attempts: ReceiptAttempt[]; truncated: boolean } = receiptAttempts) {
    mocks.apiJsonWithTimeout.mockImplementation((_service: string, _method: string, path: string) => (
      Promise.resolve(path === "/accounts/usage" ? usage : receipts)
    ));
    await act(async () => {
      root?.render(<SettingsUsage />);
      await Promise.resolve();
      await Promise.resolve();
    });
  }
  const insights = () => container.querySelector<HTMLElement>("[data-insight-cards]");
  const page = () => container.querySelector<HTMLElement>("[data-insight-page]");
  const nextPage = () => container.querySelector<HTMLButtonElement>('button[aria-label="Sonraki içgörü"]');

  it("replaces the spend chart with insight pages written from the receipts, without a suggestion pill", async () => {
    await renderUsage();
    const section = container.querySelector('[aria-labelledby="usage-spend-heading"]')!;
    expect(section.querySelector("svg[aria-label='Hesap başına kümülatif harcama grafiği']")).toBeNull();
    expect(insights()?.closest(".bui")).not.toBeNull();
    expect(page()?.dataset.insightPage).toBe("compare");
    // Codex's only receipt has no cost: the sentence speaks of the known spend and says the data is partial.
    expect(page()?.textContent).toContain("Bilinen harcamada en büyük pay Claude hesabı 1 hesabında: $0,40; bilinen harcamadaki payı %100. 1 hesabın maliyeti bilinmiyor (kısmi).");
    expect(page()?.textContent).not.toContain("en çok harcayan hesap");
    expect(container.textContent).not.toContain("Should I");
    expect(container.textContent).not.toContain("Mint Chip");
    // Two accounts made attempts today: both are compared, the bigger spender first.
    const chart = container.querySelector<HTMLCanvasElement>("[data-liveline]")!;
    expect(chart.dataset.series).toBe("claude-1,codex@invalid.test");
    expect(chart.dataset.points).toBe("48");
    expect(section.textContent).toContain("Codex hesabı 1");
    expect(section.textContent).not.toContain("invalid.test");
  });

  it("keeps the account choice: one chosen account is plotted alone", async () => {
    await renderUsage();
    const select = container.querySelector<HTMLSelectElement>('select[aria-label="Grafik hesabı"]')!;
    expect([...select.options].map((option) => option.textContent)).toEqual(["En çok harcayan iki hesap", "Claude hesabı 1", "Codex hesabı 1"]);
    await act(async () => {
      select.value = "claude-1";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(container.querySelector<HTMLCanvasElement>("[data-liveline]")!.dataset.series).toBe("claude-1");
  });

  it("reads the comparison chart by pointer and keyboard", async () => {
    await renderUsage();
    const stage = container.querySelector<HTMLElement>('[role="img"][aria-label="Hesap başına kümülatif harcama grafiği"]')!;
    stage.getBoundingClientRect = () => ({ left: 0, width: 470, top: 0, height: 166, right: 470, bottom: 166, x: 0, y: 0, toJSON: () => ({}) });
    await act(async () => { stage.dispatchEvent(new MouseEvent("pointermove", { bubbles: true, clientX: 470 })); });
    expect(stage.querySelector(".insight-chart-tooltip")?.textContent).toContain("$0,40");
    await act(async () => { stage.dispatchEvent(new MouseEvent("pointerup", { bubbles: true })); });
    expect(stage.querySelector(".insight-chart-tooltip")).toBeNull();
    await act(async () => { stage.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true })); });
    expect(stage.querySelector(".insight-chart-tooltip")?.textContent).toContain("$0,31");
  });

  it("shows the distribution page from the legend data and an hourly page only for tokens over two or more hours", async () => {
    await renderUsage();
    // One clock hour of receipts: comparison and distribution only.
    expect(container.textContent).toContain("1/2");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.dataset.insightPage).toBe("allocation");
    // Codex's cost is unknown, so the whole known spend is Claude's; Codex is not drawn and is counted instead.
    expect(page()?.textContent).toContain("Bilinen harcamanın tamamı Claude hesabı 1 hesabında. 1 hesabın maliyeti bilinmiyor (kısmi).");
    expect(page()?.textContent).not.toContain("Bugünkü harcamanın tamamı");
    const segments = [...container.querySelectorAll<HTMLButtonElement>('[role="group"][aria-label="Hesaplara göre bilinen harcama payları"] button')];
    expect(segments.map((segment) => segment.getAttribute("aria-label"))).toEqual(["Claude hesabı 1: %100"]);
    expect(page()?.textContent).toContain("Claude · 2 deneme · 17K token");

    await act(async () => root?.unmount());
    root = createRoot(container);
    await renderUsage({ attempts: [...attempts, { ...attempts[0]!, timestamp: "2026-10-07T17:05:00.000Z", cost_usd: 0.2 }], truncated: false });
    expect(container.textContent).toContain("1/3");
    await act(async () => { nextPage()!.click(); });
    await act(async () => { nextPage()!.click(); });
    expect(page()?.dataset.insightPage).toBe("hourly");
    expect(page()?.textContent).toContain("Bugün 30,5K token işlendi; en yoğun saat");
  });

  const known = attempts.filter((attempt) => attempt.cost_usd !== null);
  const codexKnown: ReceiptAttempt = { ...attempts[1]!, result: "success", input_tokens: 1_000, output_tokens: 100, cost_usd: 0.1 };

  it("states whole-data insights plainly when every receipt has a cost and the list is whole", async () => {
    await renderUsage({ attempts: known, truncated: false });
    expect(page()?.textContent).toContain("Bugün yalnız Claude hesabı 1 harcama yaptı: $0,40.");
    expect(page()?.textContent).not.toContain("kısmi");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.textContent).toContain("Bugünkü harcamanın tamamı Claude hesabı 1 hesabında.");
    expect(page()?.textContent).not.toContain("kısmi");
    expect(container.querySelector('[role="group"][aria-label="Hesaplara göre harcama payları"]')).not.toBeNull();

    await act(async () => root?.unmount());
    root = createRoot(container);
    await renderUsage({ attempts: [...known, codexKnown], truncated: false });
    expect(page()?.textContent).toContain("Bugün en çok harcayan hesap Claude hesabı 1: $0,40; toplam harcamadaki payı %80.");
    expect(page()?.textContent).toContain("toplamın %80");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.textContent).toContain("Harcama 2 hesaba dağıldı; en büyük pay Claude hesabı 1: %80.");
  });

  it("claims no spend when no receipt has a known cost, and counts the accounts whose cost is unknown", async () => {
    const unknown = attempts.map((attempt) => ({ ...attempt, cost_usd: null }));
    await renderUsage({ attempts: unknown, truncated: false });
    expect(page()?.textContent).toContain("Bugünkü kayıtlarda bilinen maliyet görünmüyor. 2 hesabın maliyeti bilinmiyor (kısmi).");
    // Nothing known to distribute: comparison only.
    expect(nextPage()).toBeNull();
    expect(container.querySelector('[data-insight-page="allocation"]')).toBeNull();
  });

  it("speaks of the known spend when one of two spending accounts has some receipts without a cost", async () => {
    await renderUsage({ attempts: [...known, codexKnown, { ...attempts[1]!, timestamp: "2026-10-07T15:30:00.000Z" }], truncated: false });
    expect(page()?.textContent).toContain("Bilinen harcamada en büyük pay Claude hesabı 1 hesabında: $0,40; bilinen harcamadaki payı %80. Bazı denemelerin maliyeti bilinmiyor (kısmi).");
    expect(page()?.textContent).toContain("bilinen harcamanın %80");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.textContent).toContain("Bilinen harcama 2 hesaba dağıldı; en büyük pay Claude hesabı 1: %80. Bazı denemelerin maliyeti bilinmiyor (kısmi).");
    expect(container.querySelector('[role="group"][aria-label="Hesaplara göre bilinen harcama payları"]')).not.toBeNull();
  });

  it("speaks of the listed receipts when the gateway cuts the list, even with every cost known", async () => {
    await renderUsage({ attempts: [...known, laterAttempt], truncated: true });
    expect(page()?.textContent).toContain("Bilinen harcamada en büyük pay Claude hesabı 1 hesabında: $0,60 (kısmi); bilinen harcamadaki payı %100. Günün önceki denemelerinden bazıları listede yer almıyor (kısmi).");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.textContent).toContain("Bilinen harcamanın tamamı Claude hesabı 1 hesabında. Günün önceki denemelerinden bazıları listede yer almıyor (kısmi).");
    await act(async () => { nextPage()!.click(); });
    expect(page()?.dataset.insightPage).toBe("hourly");
    expect(page()?.textContent).toContain("Listedeki kayıtlarda 30,5K token işlendi; en yoğun saat");
    expect(page()?.textContent).toContain("Günün önceki denemelerinden bazıları listede yer almıyor (kısmi).");
    expect(page()?.textContent).toContain("30,5K token (kısmi)");
    expect(page()?.textContent).not.toContain("Bugün 30,5K token");
  });

  it("writes why the spend is partial", () => {
    expect(usagePartialNote(known, false)).toBe("");
    expect(usagePartialNote(attempts, false)).toBe("1 hesabın maliyeti bilinmiyor (kısmi).");
    expect(usagePartialNote([...attempts, { ...attempts[0]!, cost_usd: null }], true)).toBe(
      "1 hesabın maliyeti bilinmiyor; diğer hesaplarda da bazı denemelerin maliyeti bilinmiyor; günün önceki denemelerinden bazıları listede yer almıyor (kısmi).");
    expect(usagePartialNote([], true)).toBe("Günün önceki denemelerinden bazıları listede yer almıyor (kısmi).");
  });

  it("keeps the no-receipt empty state and draws no insight", async () => {
    await renderUsage({ attempts: [], truncated: false });
    const section = container.querySelector('[aria-labelledby="usage-spend-heading"]')!;
    expect(section.textContent).toContain("Bugün henüz kullanım yok.");
    expect(insights()).toBeNull();
  });

  it("draws a still chart under reduced motion and the canvas again when it is turned off", async () => {
    document.documentElement.dataset.reducedMotion = "true";
    await renderUsage();
    expect(container.querySelector("[data-insight-still-chart]")).not.toBeNull();
    expect(container.querySelector("[data-liveline]")).toBeNull();
    await act(async () => { delete document.documentElement.dataset.reducedMotion; });
    await act(async () => { await Promise.resolve(); });
    expect(container.querySelector("[data-insight-still-chart]")).toBeNull();
    expect(container.querySelector("[data-liveline]")).not.toBeNull();
  });

  const clock = (time: number) => new Intl.DateTimeFormat("tr-TR", { hour: "2-digit", minute: "2-digit" }).format(new Date(time));
  const laterAttempt = { ...attempts[0]!, timestamp: "2026-10-07T17:05:00.000Z", cost_usd: 0.2 };

  it("labels the chart's time axis with the receipts' clock, not the chart's own seconds", async () => {
    await renderUsage();
    const compare = container.querySelector<HTMLCanvasElement>("[data-liveline]")!;
    expect(compare.dataset.labels).toBe(`${clock(Date.parse(attempts[0]!.timestamp))}–${clock(Date.parse(attempts[2]!.timestamp))}`);
    expect(compare.dataset.badge).toBe("false");

    await act(async () => root?.unmount());
    root = createRoot(container);
    await renderUsage({ attempts: [...attempts, laterAttempt], truncated: false });
    await act(async () => { nextPage()!.click(); });
    await act(async () => { nextPage()!.click(); });
    const hours = hourlyUsage([...attempts, laterAttempt]);
    const trend = container.querySelector<HTMLCanvasElement>("[data-liveline]")!;
    expect(trend.dataset.labels).toBe(`${clock(hours[0]!.time)}–${clock(hours.at(-1)!.time)}`);
    expect(trend.dataset.badge).toBe("false");
    // The points end at "now" and start just inside the 60-second window, so none falls off its left edge.
    expect(Number(trend.dataset.span)).toBeCloseTo(60 - 0.9 - 0.6, 6);
  });

  it("redraws the hourly chart for the chosen metric", async () => {
    await renderUsage({ attempts: [...attempts, laterAttempt], truncated: false });
    await act(async () => { nextPage()!.click(); });
    await act(async () => { nextPage()!.click(); });
    const chart = () => container.querySelector<HTMLCanvasElement>("[data-liveline]")!;
    expect(chart().dataset.values).toBe("17000,0,13500");
    const mounts = mocks.chartMounts;
    const cost = [...container.querySelectorAll<HTMLButtonElement>("button[aria-pressed]")].find((button) => button.textContent === "Harcama")!;
    await act(async () => { cost.click(); });
    expect(chart().dataset.values!.split(",").map(Number)).toEqual([expect.closeTo(0.4, 6), 0, 0.2]);
    // A new chart, since the library would keep drawing the token line it was paused with.
    expect(mocks.chartMounts).toBe(mounts + 1);
    // A re-render with the same data (the 60-second poll) keeps the chart.
    await act(async () => { root?.render(<SettingsUsage />); });
    expect(mocks.chartMounts).toBe(mounts + 1);
  });

  it("puts the hover cursor where the line's points are drawn", async () => {
    await renderUsage();
    const stage = container.querySelector<HTMLElement>('[role="img"][aria-label="Hesap başına kümülatif harcama grafiği"]')!;
    const cursor = () => stage.querySelector<HTMLElement>(".insight-chart-cursor")!.style.left;
    await act(async () => { stage.dispatchEvent(new KeyboardEvent("keydown", { key: "Home", bubbles: true })); });
    expect(cursor()).toBe("1%");
    await act(async () => { stage.dispatchEvent(new KeyboardEvent("keydown", { key: "End", bubbles: true })); });
    expect(cursor()).toBe("98.5%");
  });

  it("names the chart's per-line show / hide buttons after their accounts", async () => {
    await renderUsage();
    const buttons = [...container.querySelectorAll<HTMLButtonElement>('[data-insight-card="compare"] [role="img"] button')];
    expect(buttons.map((button) => button.getAttribute("aria-label"))).toEqual([
      "Claude hesabı 1 çizgisini göster / gizle", "Codex hesabı 1 çizgisini göster / gizle"]);
  });

  it("samples cumulative spend evenly between the first and last receipt", () => {
    const points = cumulativeReceiptChartPoints(attempts);
    const times = chartSampleTimes(points);
    expect(times).toHaveLength(48);
    expect(times[0]).toBe(Date.parse("2026-10-07T15:10:00.000Z"));
    expect(times.at(-1)).toBe(Date.parse("2026-10-07T15:24:00.000Z"));
    const values = cumulativeAt(points, "claude-1", times);
    expect(values[0]).toBe(0.31);
    expect(values.at(-1)).toBe(0.4);
    expect(cumulativeAt(points, "codex@invalid.test", times).every((value) => value === 0)).toBe(true);
    // A lone receipt still spans a minute.
    const lone = chartSampleTimes(cumulativeReceiptChartPoints([attempts[0]!]));
    expect(lone.at(-1)! - lone[0]!).toBe(60_000);
  });

  it("buckets tokens and spend per clock hour, filling empty hours", () => {
    const buckets = hourlyUsage([...attempts, { ...attempts[0]!, timestamp: "2026-10-07T17:05:00.000Z" }]);
    expect(buckets).toHaveLength(3);
    expect(buckets.map((bucket) => bucket.tokens)).toEqual([17_000, 0, 13_500]);
    expect(buckets[0]!.cost).toBeCloseTo(0.4);
  });
});
