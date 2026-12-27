// Adapted from Orca (https://github.com/stablyai/orca), MIT License, Copyright (c) 2026 Lovecast Inc.
import { providerBrand } from "@/lib/provider-brands";
import { ProviderLogo } from "@/components/app/settings-accounts";
import { formatQuotaTime, providerName, quotaCopy, usageAccountLabel, windowLabel, type ProviderUsageAccount, type UsageWindow } from "@/lib/provider-usage";
import { t } from "@amadeus/chat-core/i18n";

function UsageMetric({ window }: { window: UsageWindow }) {
  const used = typeof window.percent_used === "number" && Number.isFinite(window.percent_used)
    ? Math.min(100, Math.max(0, window.percent_used)) : null;
  const label = windowLabel(window);
  return <span className="block">
    <span className="flex items-baseline justify-between gap-3">
      <span>{label}</span>
      <span className="tabular-nums">{used === null ? t("bilinmiyor") : t("%{percent}", { percent: Math.round(used) })}</span>
    </span>
    <span role="meter" aria-label={label} aria-valuemin={0} aria-valuemax={100}
      aria-valuenow={used ?? undefined} aria-valuetext={used === null ? t("bilinmiyor") : t("%{percent}", { percent: used })}
      className="mt-1 block h-1.5 w-full overflow-hidden rounded-full bg-muted">
      {used !== null && <span className={`block h-full rounded-full ${used >= 90 ? "bg-error" : used >= 75 ? "bg-warning" : "bg-muted-foreground"}`} style={{ width: `${used}%` }} />}
    </span>
    <span className="mt-1 block text-[12px] leading-4 text-muted-foreground">{t("Yenilenme:")}{" "}<time dateTime={window.resets_at ?? undefined}>{formatQuotaTime(window.resets_at)}</time></span>
  </span>;
}

export function AccountUsageWindows({ account }: { account: ProviderUsageAccount }) {
  const copy = quotaCopy(account);
  return <span className="flex flex-col gap-2.5">
    {(account.windows ?? []).map((window, index) => <UsageMetric key={`${window.kind}-${index}`} window={window} />)}
    {copy && <span className={account.quota_state === "auth_expired" ? "text-warning" : "text-muted-foreground"}>{copy}</span>}
    {account.stale && <span className="text-warning">{t("Eski veri")}</span>}
  </span>;
}

export function UsageRosterPanel({ accounts }: { accounts: ProviderUsageAccount[] }) {
  if (accounts.length === 0) return <p className="text-muted-foreground">{t("Kayıtlı hesap yok.")}</p>;
  return <div className="space-y-5">
    {accounts.map((account) => <section key={`${account.brand}:${account.id}`}>
      <h3 className="mb-2 flex items-center gap-2 font-medium">
        <ProviderLogo provider={{ id: account.brand, label: providerName(account.brand), logo_id: providerBrand(account.brand)?.logo_id ?? account.brand, kind: "cloud_cli", unit: "" }} size={14} />
        <span className="min-w-0 flex-1 truncate">{usageAccountLabel(account, accounts)}</span>
        <span className="text-[12px] font-normal text-muted-foreground">{account.active ? t("Kullanılıyor") : t("Yedekte")}</span>
      </h3>
      <AccountUsageWindows account={account} />
      <p className="mt-2 text-[12px] leading-4 text-text-dim">{t("Son güncelleme:")}{" "}<time dateTime={account.quota_updated_at ?? undefined}>{formatQuotaTime(account.quota_updated_at)}</time></p>
    </section>)}
  </div>;
}
