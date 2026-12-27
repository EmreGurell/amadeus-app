// Adapted from Orca (https://github.com/stablyai/orca), MIT License, Copyright (c) 2026 Lovecast Inc.
import { providerBrand } from "@/lib/provider-brands";
import { locale, t } from "@amadeus/chat-core/i18n";

export interface UsageWindow {
  kind: "five_hour" | "weekly" | "weekly_model" | "primary" | "secondary";
  percent_used: number | null;
  resets_at: string | null;
  window_minutes?: number;
  label?: string;
}

export interface ProviderUsageAccount {
  id: string;
  brand: string;
  active: boolean;
  last_attempt_at?: string | null;
  provider_quota_known: boolean;
  windows?: UsageWindow[];
  quota_state?: "ok" | "auth_expired" | "unavailable" | "unsupported";
  quota_updated_at?: string | null;
  stale?: boolean;
}

export interface AccountsUsage { date: string; accounts: ProviderUsageAccount[] }

export function providerName(brand: string): string {
  return providerBrand(brand)?.label ?? brand;
}

// Usage surfaces never need the CLI identity, which can contain an email address.
export function usageAccountLabel(account: ProviderUsageAccount, accounts: ProviderUsageAccount[]): string {
  const ordinal = accounts.filter((row) => row.brand === account.brand).findIndex((row) => row.id === account.id) + 1;
  return t("{providerName} hesabı {value}", { providerName: providerName(account.brand), value: Math.max(1, ordinal) });
}

/** The display label of an account id ("Claude hesabı 2"), or undefined when the id is not in the list: a raw id is
 *  never shown (it can be an email address). */
export function accountDisplayLabel(id: string | undefined, accounts: readonly ProviderUsageAccount[] | null | undefined): string | undefined {
  if (!id || !accounts) return undefined;
  const account = accounts.find((row) => row.id === id);
  return account ? usageAccountLabel(account, [...accounts]) : undefined;
}

export function quotaCopy(account: ProviderUsageAccount): string {
  switch (account.quota_state) {
    case "auth_expired": return t("Oturum süresi doldu, yeniden giriş gerekiyor.");
    case "unavailable": return t("Kullanım şu anda alınamıyor. Bağlantıyı kontrol edip tekrar dene.");
    case "unsupported": return t("Sağlayıcı kotası desteklenmiyor.");
    default: return account.provider_quota_known && account.windows?.length ? "" : t("Sağlayıcı kotası bilinmiyor.");
  }
}

export function windowLabel(window: UsageWindow): string {
  if (window.kind === "five_hour") return t("5 saat");
  if (window.kind === "weekly") return t("Haftalık");
  if (window.kind === "weekly_model") return t("Haftalık {windowLabel}", { windowLabel: window.label ?? t("model") });
  if (window.window_minutes === 300) return t("5 saat");
  if (window.window_minutes === 10_080) return t("Haftalık");
  if (window.window_minutes) return window.window_minutes % 60 === 0 ? t("{windowminutes} saat", { windowminutes: window.window_minutes / 60 }) : t("{minutes} dk", { minutes: window.window_minutes });
  return window.kind === "primary" ? t("Kısa dönem") : t("Uzun dönem");
}

export function formatQuotaTime(value: string | null | undefined): string {
  if (!value || !Number.isFinite(Date.parse(value))) return t("bilinmiyor");
  return new Intl.DateTimeFormat(locale(), { day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit" }).format(new Date(value));
}

// Ollama runs here and some keys report no limit at all: neither has anything to show.
export function listedAccounts(accounts: ProviderUsageAccount[]): ProviderUsageAccount[] {
  return accounts.filter((account) => account.brand !== "ollama" && account.quota_state !== "unsupported");
}

// The active account's limit that is closest to running out.
export function fullestWindow(accounts: ProviderUsageAccount[]): { account: ProviderUsageAccount; window: UsageWindow; used: number } | null {
  let fullest: { account: ProviderUsageAccount; window: UsageWindow; used: number } | null = null;
  for (const account of accounts) {
    if (!account.active || account.stale) continue;
    for (const window of account.windows ?? []) {
      const used = window.percent_used;
      if (typeof used === "number" && Number.isFinite(used) && used > (fullest?.used ?? -1)) fullest = { account, window, used };
    }
  }
  return fullest;
}
