import { useEffect, useState } from "react";
import { invoke } from "@tauri-apps/api/core";
import { Brain, Database } from "@/components/icons";
import { CustomizeListMessage, CustomizeSection, matchesCustomizeSearch } from "@/components/app/customize/customize-list";
import { GitHubLogoIcon } from "@/components/app/icons";
import { LongMemorySection } from "@/components/app/customize/long-memory-section";
import { MemoryReviewSection } from "@/components/app/customize/memory-review-section";
import { MemorySyncDialog } from "@/components/app/customize/memory-sync-dialog";
import { MemoryVaultDialog } from "@/components/app/customize/memory-vault-dialog";
import { vaultRepoLabel } from "@/components/app/customize/memory-dialog-ui";
import { useMemoryStatus, type ResourceState } from "@/hooks/use-memory-status";
import { t } from "@amadeus/chat-core/i18n";

function relativeCommitTime(value: string | null): string {
  if (!value) return t("son commit henüz yok");
  const timestamp = new Date(value).getTime();
  if (!Number.isFinite(timestamp)) return t("son commit zamanı bilinmiyor");
  const minutes = Math.max(0, Math.floor((Date.now() - timestamp) / 60_000));
  if (minutes < 1) return t("son commit şimdi");
  if (minutes < 60) return t("son commit {minutes} dk önce", { minutes });
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t("son commit {hours} sa önce", { hours });
  return t("son commit {hours} gün önce", { hours: Math.floor(hours / 24) });
}

function abbreviateHome(path: string, home: string): string {
  const normalizedHome = home.replace(/[\\/]+$/, "");
  if (!normalizedHome || (path !== normalizedHome && !path.startsWith(`${normalizedHome}/`) && !path.startsWith(`${normalizedHome}\\`))) return path;
  return `~${path.slice(normalizedHome.length)}`;
}

function readyValue<T>(resource: ResourceState<T>): T | null {
  return resource.kind === "ready" ? resource.value : null;
}

function MemoryRow({
  icon,
  title,
  subtitle,
  status,
  tone,
  actionLabel,
  onAction,
  onRowClick,
}: {
  icon: React.ReactNode;
  title: string;
  subtitle: string;
  status: string;
  tone: "success" | "error" | "muted";
  actionLabel: string;
  onAction: () => void;
  onRowClick?: () => void;
}) {
  const toneClass = tone === "success" ? "text-success" : tone === "error" ? "text-error" : "text-muted-foreground";
  return (
    <div className="grid min-h-[68px] grid-cols-[20px_minmax(0,1fr)_100px_96px] items-center gap-5 border-b border-[var(--settings-row-divider)] py-2">
      <span aria-hidden="true" className="flex size-5 items-center justify-center text-muted-foreground">{icon}</span>
      <button className="min-w-0 text-left" onClick={onRowClick ?? onAction} type="button">
        <span className="block truncate text-[13px] leading-[17px] font-medium text-foreground">{title}</span>
        <span className="block truncate text-[12px] leading-4 text-text-dim">{subtitle}</span>
      </button>
      <span className={`truncate text-right text-[12px] leading-4 font-medium ${toneClass}`}>{status}</span>
      <button className="h-8 min-w-[88px] rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)]" onClick={onAction} type="button">{actionLabel}</button>
    </div>
  );
}

export function MemoryTab({ query }: { query: string }) {
  const { vaultConfig, syncStatus, pending, refresh } = useMemoryStatus();
  const [home, setHome] = useState("");
  const [syncOpen, setSyncOpen] = useState(false);
  const [vaultOpen, setVaultOpen] = useState(false);
  const resources = [vaultConfig, syncStatus, pending];
  const config = readyValue(vaultConfig);
  const sync = readyValue(syncStatus);
  const proposals = readyValue(pending) ?? [];

  useEffect(() => {
    let live = true;
    void invoke<string>("desktop_home_dir").then((value) => { if (live) setHome(value); }).catch((error: unknown) => {
      console.warn("Kullanıcı dizini alınamadı:", error);
    });
    return () => { live = false; };
  }, []);

  if (resources.some((resource) => resource.kind === "loading")) return <CustomizeListMessage>{t("Yükleniyor…")}</CustomizeListMessage>;

  const repo = vaultRepoLabel(sync?.repo_url || config?.repo_url || "");
  const commit = syncStatus.kind === "error" ? t("son eşitleme bilgisi alınamadı") : relativeCommitTime(sync?.last_commit_at ?? sync?.last_synced_at ?? null);
  const subtitle = [repo, sync?.branch, commit].filter(Boolean).join(" · ");
  const syncFailed = syncStatus.kind === "error" || Boolean(sync?.last_error);
  const hasSynced = Boolean(sync?.last_success_at || sync?.last_synced_at);
  const syncState = sync?.in_progress ? t("Eşitleniyor…") : syncFailed ? t("Hata") : hasSynced ? t("Eşitlendi") : t("Eşitleme bekliyor");
  const clonePath = sync?.clone_path ? abbreviateHome(sync.clone_path, home) : t("Klasörün yeri alınamadı");
  const rows = [
    {
      id: "github-sync",
      title: t("GitHub'a yedekleme"),
      subtitle,
      status: syncState,
      tone: syncFailed ? "error" as const : hasSynced && !sync?.in_progress ? "success" as const : "muted" as const,
      actionLabel: t("Görüntüle"),
      icon: <GitHubLogoIcon className="brightness-0 invert" size={20} />,
      onAction: () => setSyncOpen(true),
    },
    {
      id: "obsidian-vault",
      title: t("Not klasörün"),
      subtitle: vaultConfig.kind === "error" ? t("Not klasörünün bilgisi alınamadı") : `${clonePath} · ${config?.configured ? t("Bağlı") : t("Bağlı değil")}`,
      status: vaultConfig.kind === "error" ? t("Hata") : config?.configured ? t("Bağlı") : t("Bağlı değil"),
      tone: vaultConfig.kind === "error" ? "error" as const : config?.configured ? "success" as const : "muted" as const,
      actionLabel: t("Yönet"),
      icon: <Database aria-hidden="true" className="text-[color:var(--brand-obsidian)]" size={20} strokeWidth={1.7} />,
      onAction: () => setVaultOpen(true),
    },
  ];
  const searchFiltered = rows.filter((row) => matchesCustomizeSearch(query, row.title, row.subtitle));
  const showPending = pending.kind === "ready" && pending.value.length > 0;
  const pendingRow = showPending ? {
    title: t("{proposalsLength} bellek önerisi onay bekliyor", { proposalsLength: proposals.length }),
    subtitle: t("Bekleyen öneriler"),
    status: t("Bekliyor"),
    tone: "muted" as const,
  } : null;
  const showFilteredPending = Boolean(pendingRow && matchesCustomizeSearch(query, pendingRow.title, pendingRow.subtitle));
  const showFilteredPendingError = pending.kind === "error" && matchesCustomizeSearch(query, t("Bellek önerileri"), t("Öneriler yüklenemedi."));
  const filteredRowCount = searchFiltered.length + (showFilteredPending ? 1 : 0) + (showFilteredPendingError ? 1 : 0);

  return (
    <>
      <CustomizeSection count={rows.length + (showPending || pending.kind === "error" ? 1 : 0)} title={t("Bellek")}>
        {filteredRowCount === 0
          ? <CustomizeListMessage>{query ? t("Sonuç yok") : t("Bellek kaydı yok.")}</CustomizeListMessage>
          : searchFiltered.map((row) => <MemoryRow {...row} key={row.id} />)}
        {showFilteredPending && pendingRow && <MemoryRow
          actionLabel={t("Yönet")}
          icon={<Brain aria-hidden="true" size={20} strokeWidth={1.5} />}
          onAction={() => setVaultOpen(true)}
          onRowClick={() => setVaultOpen(true)}
          status={pendingRow.status}
          subtitle={pendingRow.subtitle}
          title={pendingRow.title}
          tone={pendingRow.tone}
        />}
        {showFilteredPendingError && <MemoryRow
          actionLabel={t("Yönet")}
          icon={<Brain aria-hidden="true" size={20} strokeWidth={1.5} />}
          onAction={() => setVaultOpen(true)}
          status={t("Hata")}
          subtitle={t("Öneriler yüklenemedi.")}
          title={t("Bellek önerileri")}
          tone="error"
        />}
      </CustomizeSection>
      <div className="mt-10"><LongMemorySection query={query} /></div>
      <div className="mt-10"><MemoryReviewSection /></div>
      <MemorySyncDialog
        config={config}
        onOpenChange={setSyncOpen}
        onRefresh={refresh}
        open={syncOpen}
        status={sync}
      />
      <MemoryVaultDialog
        clonePath={clonePath}
        configured={config?.configured === true}
        onOpenChange={setVaultOpen}
        onRefresh={refresh}
        open={vaultOpen}
        proposalError={pending.kind === "error"}
        proposals={proposals}
      />
    </>
  );
}
