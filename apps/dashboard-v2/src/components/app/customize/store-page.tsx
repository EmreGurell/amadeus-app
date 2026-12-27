import { useState } from "react";
import { Plus } from "@/components/icons";
import { ClaudeSettingsDialog } from "@/components/app/customize/claude-settings-dialog";
import { ConnectionCards } from "@/components/app/customize/connection-cards";
import { ConnectorDialog } from "@/components/app/customize/connector-dialog";
import { ConnectorsTab } from "@/components/app/customize/connectors-tab";
import { PluginInstallDialog } from "@/components/app/customize/plugin-install-dialog";
import { SkillDialog } from "@/components/app/customize/skill-dialog";
import { SkillsTab } from "@/components/app/customize/skills-tab";
import { StoreTab } from "@/components/app/customize/store-tab";
import type { CustomizeTab } from "@/components/app/customize/types";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { customizeChanged } from "@/hooks/use-customize-refresh";
import { t } from "@amadeus/chat-core/i18n";

export type View = "discover" | "installed";
export type Kind = "all" | "skills" | "connectors";
type Adding = "skill" | "connection" | "plugin" | "claude";

const VIEWS: { id: View; label: string }[] = [{ id: "discover", label: t("Keşfet") }, { id: "installed", label: t("Kurulu") }];
const KINDS: { id: Kind; label: string }[] = [{ id: "all", label: t("Tümü") }, { id: "skills", label: t("Beceriler") }, { id: "connectors", label: t("Bağlantılar") }];
const FEW_CARDS = 6;
const ITEM = "text-[13px]";

function AddMenu() {
  const [adding, setAdding] = useState<Adding | null>(null);
  const props = (kind: Adding) => ({ open: adding === kind, onOpenChange: (open: boolean) => { if (!open) setAdding(null); } });
  const changed = async () => customizeChanged();
  return <>
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button className="ml-auto inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg bg-white px-3 text-[13px] font-semibold text-[color:var(--settings-background)] hover:bg-white/90" type="button"><Plus aria-hidden="true" size={13} />{t("Ekle")}</button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-[210px]">
        <DropdownMenuItem className={ITEM} onSelect={() => setAdding("skill")}>{t("Beceri yaz")}</DropdownMenuItem>
        <DropdownMenuItem className={ITEM} onSelect={() => setAdding("connection")}>{t("Başka bir bağlantı ekle")}</DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem className={ITEM} onSelect={() => setAdding("plugin")}>{t("Adresten eklenti kur")}</DropdownMenuItem>
        <DropdownMenuItem className={ITEM} onSelect={() => setAdding("claude")}>{t("Claude Code'dan aktar")}</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
    <SkillDialog {...props("skill")} onSaved={changed} />
    <ConnectorDialog {...props("connection")} onSaved={changed} />
    <PluginInstallDialog {...props("plugin")} onInstalled={changed} />
    <ClaudeSettingsDialog {...props("claude")} onImported={changed} />
  </>;
}

export interface StoreFilter { view: View; kind: Kind }

export const storeStart = (tab: CustomizeTab): StoreFilter =>
  tab === "skills" || tab === "connectors" ? { view: "installed", kind: tab } : { view: "discover", kind: "all" };

/** The store: what can be added and what is already here, skills and connections together behind one filter. */
export function StorePage({ tab, query, filter: { view, kind }, onFilter, onTabChange }: { tab: CustomizeTab; query: string; filter: StoreFilter; onFilter: (filter: StoreFilter) => void; onTabChange: (tab: CustomizeTab) => void }) {
  const pick = (change: Partial<{ view: View; kind: Kind }>) => {
    onFilter({ view, kind, ...change });
    // The address no longer matches the filter; without this, opening it again would change nothing.
    if (tab !== "store") onTabChange("store");
  };
  const skills = kind !== "connectors", connectors = kind !== "skills", all = kind === "all";

  return <>
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
      <div aria-label={t("Mağaza görünümü")} className="flex rounded-lg border border-[var(--customize-divider)] bg-[var(--customize-input)] p-0.5" role="group">
        {VIEWS.map((one) => <button aria-pressed={view === one.id} className={`h-7 rounded-md px-3.5 text-[13px] transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${view === one.id ? "bg-[var(--customize-selected)] font-semibold text-foreground" : "font-medium text-muted-foreground hover:text-foreground"}`} key={one.id} onClick={() => pick({ view: one.id })} type="button">{one.label}</button>)}
      </div>
      <div aria-label={t("Süz")} className="flex items-center gap-1" role="group">
        {KINDS.map((one) => <button aria-pressed={kind === one.id} className={`h-8 rounded-lg px-3 text-[13px] transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${kind === one.id ? "bg-[var(--settings-selected)] font-medium text-foreground" : "text-muted-foreground hover:text-foreground"}`} key={one.id} onClick={() => pick({ kind: one.id })} type="button">{one.label}</button>)}
      </div>
      <AddMenu />
    </div>
    <div className="mt-6 grid gap-10">
      {connectors && <div className="min-w-0">{view === "discover"
        ? <ConnectionCards limit={all ? FEW_CARDS : undefined} onShowAll={() => pick({ kind: "connectors" })} query={query} />
        : <ConnectorsTab limit={all ? FEW_CARDS : undefined} query={query} />}</div>}
      {skills && <div className="min-w-0">{view === "discover"
        ? <StoreTab query={query} />
        : <SkillsTab limit={all ? FEW_CARDS : undefined} onOpenStore={() => pick({ view: "discover", kind: "skills" })} query={query} />}</div>}
    </div>
  </>;
}
