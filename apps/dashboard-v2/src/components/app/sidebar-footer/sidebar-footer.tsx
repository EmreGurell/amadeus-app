import { useCallback, useEffect, useState, type ComponentProps, type ReactNode } from "react";
import { invoke } from "@tauri-apps/api/core";
import { Archive, ChartColumn, ChevronRight, CircleArrowUp, Coffee, Gauge, Settings } from "@/components/icons";
import { AppUpdateButton, appUpdateText } from "@/components/app/settings-app-update";
import { CliUpdatesView } from "@/components/app/settings-cli-updates";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { useAppUpdate } from "@/hooks/use-app-update";
import { useCliUpdates } from "@/hooks/use-cli-updates";
import { useShortcutOverrides } from "@/hooks/use-shortcuts";
import { useVisiblePoll } from "@/hooks/use-visible-poll";
import { apiJsonWithTimeout, type ChatSession, type GroupRoom } from "@/lib/api";
import { formatVersionLabel, readBuildInfo, resolveAppVersion, versionTooltip } from "@/lib/app-version";
import { fullestWindow, listedAccounts, usageAccountLabel, windowLabel, type AccountsUsage } from "@/lib/provider-usage";
import { ariaKeyShortcutsFor, shortcutHint } from "@/lib/shortcuts";
import { UsageRosterPanel } from "./provider-usage";
import { ResourcePanel, resourceTitles, type ResourceSnapshot } from "./resource-usage";
import { t } from "@amadeus/chat-core/i18n";

const USAGE_POLL_MS = 60_000;
const RESOURCE_POLL_MS = 5_000;
const NEARLY_FULL = 90;

type Mark = "info" | "warning";
type FooterIconProps = ComponentProps<"button"> & { label: string; mark?: Mark };

function FooterIcon({ label, mark, children, className = "", title = label, ...props }: FooterIconProps) {
  return <button aria-label={label} title={title} type="button" {...props}
    className={`relative flex size-8 items-center justify-center rounded-lg text-[var(--sidebar-nav-rest)] hover:bg-surface hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring focus-visible:outline-none data-[state=open]:bg-surface data-[state=open]:text-foreground ${className}`}>
    {children}
    {mark && <span aria-hidden="true" data-mark={mark} className={`absolute right-1 bottom-1 size-[7px] rounded-full ring-2 ring-sidebar ${mark === "warning" ? "bg-warning" : "bg-[var(--tone-60a5fa)]"}`} />}
  </button>;
}

function FooterPanel({ title, wide = false, align, children }: { title: string; wide?: boolean; align: "start" | "end"; children: ReactNode }) {
  return <PopoverContent side="top" align={align} collisionPadding={12} aria-label={title} className={`${wide ? "w-[440px]" : "w-[340px]"} max-h-[min(560px,80vh)] rounded-xl p-4 text-[13px] leading-[18px]`}>
    <h2 className="mb-3 text-[14px] leading-5 font-semibold">{title}</h2>
    {children}
  </PopoverContent>;
}

function useAppVersion(): { label: string; details?: string } {
  const [info] = useState(readBuildInfo);
  const [version, setVersion] = useState(info.version);
  useEffect(() => {
    let cancelled = false;
    const native = "__TAURI_INTERNALS__" in window ? async () => (await import("@tauri-apps/api/app")).getVersion() : null;
    void resolveAppVersion(native, info.version).then((value) => { if (!cancelled && value) setVersion(value); });
    return () => { cancelled = true; };
  }, [info]);
  return { label: formatVersionLabel(version), details: version ? versionTooltip(version, info) : undefined };
}

function UpdatesButton() {
  const updates = useCliUpdates();
  const version = useAppVersion();
  const { status, phase } = useAppUpdate({ watch: true });
  const ready = "update" in phase && phase.update !== undefined;
  const { state } = updates;
  const tools = state.kind === "ready" && state.value.enabled ? state.value.tools : [];
  const mark: Mark | undefined = tools.some((tool) => tool.state === "error") ? "warning"
    : ready || tools.some((tool) => tool.state === "waiting" || tool.state === "busy") ? "info" : undefined;
  return <Popover onOpenChange={(open) => { if (open) void updates.reload(); }}>
    <PopoverTrigger asChild><FooterIcon label={t("Güncellemeler")} mark={mark}><CircleArrowUp size={18} /></FooterIcon></PopoverTrigger>
    <FooterPanel title={t("Güncellemeler")} align="start">
      <div className="mb-3 flex items-center justify-between gap-4" title={version.details}>
        <span>{t("Amadeus")}</span><span aria-label={t("Uygulama sürümü")} className="text-muted-foreground tabular-nums">{version.label || t("sürüm bilinmiyor")}</span>
      </div>
      {status?.supported && (ready || phase.kind === "failed") && <div className="mb-4 flex items-center justify-between gap-4">
        <p className={`min-w-0 text-[12px] leading-4 ${phase.kind === "failed" ? "text-error-soft" : "text-muted-foreground"}`} role="status">{appUpdateText(phase)}</p>
        <AppUpdateButton phase={phase} />
      </div>}
      <CliUpdatesView updates={updates} />
    </FooterPanel>
  </Popover>;
}

function ResourcesButton({ sessions, rooms }: { sessions: ChatSession[]; rooms: GroupRoom[] }) {
  const [open, setOpen] = useState(false);
  const load = useCallback((signal: AbortSignal) =>
    apiJsonWithTimeout<ResourceSnapshot>("gateway", "GET", "/v1/system/resources", undefined, 8000, signal), []);
  const resources = useVisiblePoll(load, RESOURCE_POLL_MS, open);
  return <Popover open={open} onOpenChange={setOpen}>
    <PopoverTrigger asChild><FooterIcon label={t("Kaynak izleyici")}><ChartColumn size={18} /></FooterIcon></PopoverTrigger>
    <FooterPanel title={t("Kaynak izleyici")} align="end" wide>
      <ResourcePanel snapshot={resources.data} failed={resources.failed} titles={open ? resourceTitles(sessions, rooms) : new Map()} refresh={resources.refresh} />
    </FooterPanel>
  </Popover>;
}

function UsageButton() {
  const load = useCallback((signal: AbortSignal) =>
    apiJsonWithTimeout<AccountsUsage>("gateway", "GET", "/v1/accounts/usage", undefined, 8000, signal), []);
  const usage = useVisiblePoll(load, USAGE_POLL_MS);
  const accounts = usage.data?.accounts ? listedAccounts(usage.data.accounts) : null;
  const full = fullestWindow(accounts ?? []);
  const nearlyFull = full !== null && full.used >= NEARLY_FULL;
  const title = nearlyFull ? t("{account}: {window} limitinin %{used} kadarı doldu", { account: usageAccountLabel(full.account, accounts!), window: windowLabel(full.window), used: Math.round(full.used) }) : t("Kullanım limitleri");
  return <Popover>
    <PopoverTrigger asChild><FooterIcon label={t("Kullanım limitleri")} title={title} mark={nearlyFull ? "warning" : undefined}><Gauge size={18} /></FooterIcon></PopoverTrigger>
    <FooterPanel title={t("Kullanım limitleri")} align="end">
      {usage.failed && <p className="mb-3 text-warning" role="status">{accounts ? t("Kullanım yenilenemedi, son bilinen değerler gösteriliyor.") : t("Kullanım alınamadı.")}</p>}
      {accounts ? <UsageRosterPanel accounts={accounts} /> : !usage.failed && <p className="text-muted-foreground">{t("Kullanım yükleniyor…")}</p>}
    </FooterPanel>
  </Popover>;
}

type KeepAwake = { supported: boolean; enabled: boolean };
// The computer stays awake while this is on; closing the app lets it sleep again.
function KeepAwakeButton() {
  const [state, setState] = useState<KeepAwake | null>(null);
  const [failed, setFailed] = useState(false);
  // What the click did, said for a moment above the button: the cup alone does not tell.
  const [said, setSaid] = useState<string | null>(null);
  useEffect(() => {
    if (!said) return;
    const timer = window.setTimeout(() => setSaid(null), 3_000);
    return () => window.clearTimeout(timer);
  }, [said]);
  useEffect(() => {
    if (!("__TAURI_INTERNALS__" in window)) return;
    let cancelled = false;
    void invoke<KeepAwake>("keep_awake_get").then((value) => { if (!cancelled) setState(value); }, () => undefined);
    return () => { cancelled = true; };
  }, []);
  if (!state?.supported) return null;
  const toggle = async () => {
    try {
      const next = await invoke<KeepAwake>("keep_awake_set", { enabled: !state.enabled });
      setState(next);
      setFailed(false);
      setSaid(next.enabled ? t("Bilgisayar uyanık kalacak") : t("Bilgisayar yine uyuyabilir"));
    } catch { setFailed(true); setSaid(t("Uyanık tutma değiştirilemedi")); }
  };
  return <div className="relative">
    <span role="status" className={`pointer-events-none absolute right-0 bottom-full z-10 mb-1.5 rounded-lg border border-white/10 bg-[var(--workspace-background)] px-2.5 py-1.5 text-[12px] leading-4 whitespace-nowrap text-foreground transition-opacity motion-reduce:transition-none ${said ? "opacity-100" : "opacity-0"}`}>{said}</span>
    <FooterIcon label={t("Bilgisayarı uyanık tut")} aria-pressed={state.enabled} mark={failed ? "warning" : undefined}
    title={failed ? t("Uyanık tutma değiştirilemedi") : state.enabled ? t("Bilgisayar uyanık tutuluyor. Kapatmak için tıkla") : t("Bilgisayarı uyanık tut: açıkken bilgisayar kendiliğinden uyumaz")}
    className={state.enabled ? "bg-warning/20 !text-[#f0b849] hover:bg-warning/30" : ""} onClick={() => void toggle()}><Coffee size={18} /></FooterIcon>
  </div>;
}

export interface SidebarFooterProps {
  viewerKey?: string;
  sessions: ChatSession[];
  rooms?: GroupRoom[];
  archivedCount: number;
  archiveOpen: boolean;
  onToggleArchive: () => void;
  onOpenSettings: () => void;
}

export function SidebarFooter({ viewerKey, sessions, rooms = [], archivedCount, archiveOpen, onToggleArchive, onOpenSettings }: SidebarFooterProps) {
  const overrides = useShortcutOverrides();
  const settingsHint = shortcutHint("settings", overrides);
  return <footer className="shrink-0 px-3 pt-1 pb-3">
    <button aria-expanded={archiveOpen} aria-label={t("Arşiv, {archivedCount} sohbet", { archivedCount })} onClick={onToggleArchive} type="button"
      className="flex h-10 w-full items-center gap-2.5 rounded-xl bg-surface/60 px-3 text-[14px] leading-5 text-foreground hover:bg-surface focus-visible:ring-1 focus-visible:ring-ring focus-visible:outline-none">
      <Archive size={16} className="text-muted-foreground" />
      <span className="font-medium">{t("Arşiv")}</span>
      <span className="text-muted-foreground tabular-nums">{archivedCount}</span>
      <ChevronRight size={14} className={`ml-auto text-muted-foreground transition-transform duration-150 motion-reduce:transition-none ${archiveOpen ? "rotate-90" : ""}`} />
    </button>
    {/* A viewer change drops the previous viewer's numbers and open panels. */}
    <div className="mt-2 flex items-center justify-between" key={viewerKey}>
      <div className="flex gap-0.5">
        <FooterIcon label={t("Ayarlar")} title={settingsHint ? t("Ayarlar ({settingsHint})", { settingsHint }) : t("Ayarlar")} aria-keyshortcuts={ariaKeyShortcutsFor("settings", overrides)} onClick={onOpenSettings}><Settings size={18} /></FooterIcon>
        <UpdatesButton />
      </div>
      <div className="flex gap-0.5">
        <ResourcesButton sessions={sessions} rooms={rooms} />
        <UsageButton />
        <KeepAwakeButton />
      </div>
    </div>
  </footer>;
}
