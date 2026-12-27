import { useCallback, useEffect, useRef, useState } from "react";
import { Eye, EyeOff, LoaderCircle, RefreshCw } from "@/components/icons";
import { CustomizeField as Field } from "@/components/app/customize/agent-dialog-ui";
import { MemoryDialogFrame, MemoryPillButton, memoryErrorMessage, memoryFieldClassName, relativeAge, vaultRepoLabel } from "@/components/app/customize/memory-dialog-ui";
import { Input } from "@/components/ui/input";
import { apiJson, apiJsonWithTimeout } from "@/lib/api";
import type { VaultConfigStatus, VaultSyncStatus } from "@/hooks/use-memory-status";
import { locale, t } from "@amadeus/chat-core/i18n";

const syncWatchIntervalMs = 1_200;
const syncWatchInitialDelayMs = 600;
const syncWatchMaxDurationMs = 90_000;

function syncState(status: VaultSyncStatus | null): { label: string; tone: "success" | "error" | "muted" } {
  if (status?.in_progress) return { label: t("Senkronize ediliyor…"), tone: "muted" };
  if (status?.last_error) return { label: t("Hata"), tone: "error" };
  const attempt = status?.last_attempt_at ? Date.parse(status.last_attempt_at) : 0;
  const success = status?.last_success_at ? Date.parse(status.last_success_at) : 0;
  if (status?.last_attempt_at && attempt > success) return { label: t("Senkron bekliyor"), tone: "muted" };
  return status?.last_success_at || status?.last_synced_at
    ? { label: t("Senkron"), tone: "success" }
    : { label: t("Senkron bekliyor"), tone: "muted" };
}

function syncDate(value: string | null | undefined): string {
  if (!value) return t("henüz yok");
  const date = new Date(value);
  if (!Number.isFinite(date.getTime())) return t("henüz yok");
  return `${new Intl.DateTimeFormat(locale(), { dateStyle: "medium", timeStyle: "short" }).format(date)} · ${relativeAge(value)}`;
}

function StatusCard({ status, config }: { status: VaultSyncStatus | null; config: VaultConfigStatus | null }) {
  const state = syncState(status);
  const repo = vaultRepoLabel(status?.repo_url || config?.repo_url || "");
  const tone = state.tone === "success" ? "bg-success" : state.tone === "error" ? "bg-error" : "bg-muted-foreground";
  const text = state.tone === "success" ? "text-success" : state.tone === "error" ? "text-error" : "text-muted-foreground";
  return <div className="rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-1">
    <InfoLine label={t("Depo")}><span className="truncate font-mono text-foreground">{repo}</span></InfoLine>
    <InfoLine label={t("Durum")}><span className={`inline-flex items-center gap-1.5 ${text}`}><span className={`size-1.5 rounded-full ${tone}`} />{state.label}</span></InfoLine>
    {status?.last_error && <p className="border-b border-[var(--customize-divider)] py-2 pl-[112px] text-[12px] leading-4 text-error">{status.last_error}</p>}
    <InfoLine label={t("Son senkron")}><span className="text-foreground">{syncDate(status?.last_success_at)}</span></InfoLine>
  </div>;
}

function InfoLine({ label, children }: { label: string; children: React.ReactNode }) {
  return <div className="grid grid-cols-[112px_minmax(0,1fr)] items-center gap-2 border-b border-[var(--customize-divider)] py-2 last:border-b-0"><span className="text-[12px] text-muted-foreground">{label}</span><div className="min-w-0 text-[13px]">{children}</div></div>;
}

function useSyncWatch(open: boolean, repo: string | null, baselineAttempt: string | null, onRefresh: () => Promise<unknown>, done: () => void) {
  useEffect(() => {
    if (!open || !repo) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const startedAt = Date.now();
    const poll = async () => {
      try {
        const latest = await apiJson<VaultSyncStatus>("gateway", "GET", "/v1/vault/sync-status");
        await onRefresh();
        const attempt = latest.last_attempt_at ? Date.parse(latest.last_attempt_at) : 0;
        const baseline = baselineAttempt ? Date.parse(baselineAttempt) : 0;
        const advanced = attempt > baseline;
        const completed = advanced && !latest.in_progress;
        if (completed && (latest.last_error || latest.repo_url === repo)) {
          if (live) done();
          return;
        }
      } catch (error) {
        console.warn("Vault senkron durumu yenilenemedi:", error);
      }
      if (live && Date.now() - startedAt < syncWatchMaxDurationMs) timer = setTimeout(() => { void poll(); }, syncWatchIntervalMs);
      else if (live) done();
    };
    timer = setTimeout(() => { void poll(); }, syncWatchInitialDelayMs);
    return () => { live = false; if (timer) clearTimeout(timer); };
  }, [baselineAttempt, done, onRefresh, open, repo]);
}

export function MemorySyncDialog({ open, onOpenChange, onRefresh, config, status }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onRefresh: () => Promise<unknown>;
  config: VaultConfigStatus | null;
  status: VaultSyncStatus | null;
}) {
  const [repoUrl, setRepoUrl] = useState("");
  const [token, setToken] = useState("");
  const [showToken, setShowToken] = useState(false);
  const [busy, setBusy] = useState(false);
  const [syncing, setSyncing] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [writeAccess, setWriteAccess] = useState<"verified" | "unverified" | null>(null);
  const [syncError, setSyncError] = useState<string | null>(null);
  const [watchingRepo, setWatchingRepo] = useState<string | null>(null);
  const [attemptBeforeSave, setAttemptBeforeSave] = useState<string | null>(null);
  const wasOpen = useRef(false);
  const completeWatch = useCallback(() => setWatchingRepo(null), []);
  useEffect(() => {
    if (open && !wasOpen.current) {
      setRepoUrl(config?.repo_url ?? ""); setToken(""); setShowToken(false); setError(null); setWriteAccess(null); setSyncError(null); setWatchingRepo(null);
    }
    wasOpen.current = open;
  }, [config?.repo_url, open]);
  useSyncWatch(open, watchingRepo, attemptBeforeSave, onRefresh, completeWatch);

  const hasRepo = repoUrl.trim().length > 0;
  const hasNewToken = token.trim().length > 0;
  const canSave = hasRepo && hasNewToken;
  const close = (next: boolean) => { if (!busy && !syncing) onOpenChange(next); };

  async function synchronize() {
    setSyncing(true); setSyncError(null);
    try {
      await apiJsonWithTimeout("gateway", "POST", "/v1/vault/sync", {}, 65_000);
      await onRefresh();
    } catch (cause) {
      setSyncError(memoryErrorMessage(cause));
      await onRefresh();
    } finally { setSyncing(false); }
  }

  async function save() {
    if (!canSave || busy) return;
    const nextRepo = repoUrl.trim();
    setBusy(true); setError(null); setAttemptBeforeSave(status?.last_attempt_at ?? null);
    try {
      const response = await apiJson<{ write_access?: "verified" | "unverified" }>("gateway", "POST", "/v1/config/vault", { repo_url: nextRepo, oauth_token: token.trim() });
      setWriteAccess(response.write_access ?? null);
      setToken(""); setRepoUrl(nextRepo); setWatchingRepo(nextRepo);
      await onRefresh();
    } catch (cause) { setError(memoryErrorMessage(cause)); }
    finally { setBusy(false); }
  }

  return <MemoryDialogFrame description={t("Vault deposu Amadeus'un yerel kopyasına buradan çekilir.")} footer={<>
    <div />
    <div className="flex gap-2"><MemoryPillButton disabled={busy || syncing} onClick={() => close(false)}>{t("Vazgeç")}</MemoryPillButton><MemoryPillButton disabled={!canSave || busy || syncing} onClick={() => void save()} variant="primary">{busy && <LoaderCircle aria-hidden="true" className="animate-spin" size={13} />}{busy ? t("Erişim doğrulanıyor…") : t("Kaydet")}</MemoryPillButton></div>
  </>} onOpenChange={close} open={open} size="sync" title={t("GitHub'a yedekleme")}>
    <div className="min-h-0 flex-1 overflow-y-auto px-6 py-2">
      <div className="grid gap-3"><StatusCard config={config} status={status} />
        <div className="flex min-h-8 flex-wrap items-center gap-3">
          <MemoryPillButton disabled={syncing || busy} onClick={() => void synchronize()}>{syncing ? <LoaderCircle aria-hidden="true" className="animate-spin" size={14} /> : <RefreshCw aria-hidden="true" size={14} />}{syncing ? t("Senkronize ediliyor…") : t("Şimdi senkronize et")}</MemoryPillButton>
          <span className="text-[12px] text-[var(--customize-hint)]">{t("Arka planda düzenli olarak çekilir.")}</span>
          {syncError && <span className="text-[12px] text-error" role="alert">{syncError}</span>}
        </div>
      </div>
      <div className="my-5 border-t border-[var(--customize-divider)]" />
      <h3 className="mb-3 text-[13px] font-semibold text-foreground">{t("Depoyu değiştir")}</h3>
      <div className="grid gap-3">
        <Field label={t("Depo adresi")}><Input aria-label={t("Depo adresi")} className={`${memoryFieldClassName()} font-mono`} disabled={busy} onChange={(event) => { setRepoUrl(event.target.value); setWriteAccess(null); }} placeholder="https://github.com/owner/repo.git" value={repoUrl} /></Field>
        <Field label={<span className="flex items-center gap-2"><span>{t("GitHub erişim anahtarı")}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("depoya okuma + yazma izni")}</span></span>}>
          <div className="relative"><Input aria-label={t("GitHub erişim anahtarı")} autoComplete="new-password" className={`${memoryFieldClassName()} pr-10 font-mono`} disabled={busy} onChange={(event) => { setToken(event.target.value); setWriteAccess(null); }} placeholder={t("Değiştirmek için yeni anahtarı yaz")} type={showToken ? "text" : "password"} value={token} /><button aria-label={showToken ? t("GitHub tokenı gizle") : t("GitHub tokenı göster")} className="absolute top-1/2 right-2 flex size-6 -translate-y-1/2 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground" onClick={() => setShowToken((value) => !value)} type="button">{showToken ? <EyeOff size={15} /> : <Eye size={15} />}</button></div>
        </Field>
        <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("Kayıtlı anahtar burada gösterilmez. Yenilemek için depo adresini değiştirmeden yeni anahtarı yaz.")}</p>
        {error && <p className="text-[12px] leading-4 text-error" role="alert">{error}</p>}
        {writeAccess === "unverified" && <p className="text-[12px] leading-4 text-warning" role="status">{t("Yazma izni doğrulanamadı.")}</p>}
        {watchingRepo && <p className="text-[12px] leading-4 text-muted-foreground" role="status">{t("Yeni depo klonlanıyor; senkron durumu güncelleniyor.")}</p>}
      </div>
    </div>
  </MemoryDialogFrame>;
}
