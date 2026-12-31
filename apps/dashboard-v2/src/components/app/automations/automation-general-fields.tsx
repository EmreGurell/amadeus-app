import { useState } from "react";
import { addFolderFromComputer, useFolders } from "@/lib/add-folder";
import { Check, ChevronDown, LoaderCircle, Sparkles, WandSparkles } from "@/components/icons";
import { AgentField, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import { Switch } from "@/components/ui/switch";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { AutomationTargetSelect } from "./automation-target-select";
import type { ModelPickerCatalog } from "@/components/app/model-picker";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { AccountStatus, Project, Provider } from "@/lib/api";
import type { AutomationForm } from "./automation-form";
import type { AutomationTarget } from "./automation-types";
import { automationAgentTargetStatus } from "./automation-target-health";
import { t } from "@amadeus/chat-core/i18n";

function EnabledToggle({ value, onChange }: { value: boolean; onChange: (value: boolean) => void }) {
  return <Switch aria-label={t("Etkin")} checked={value} onCheckedChange={onChange} />;
}

function ProjectSelect({ projects: listedProjects, local, value, onChange }: {
  projects: Project[];
  // This computer's automations; a server's work in the server's folders.
  local: boolean;
  value: number | null;
  onChange: (projectId: number) => void;
}) {
  const folders = useFolders(listedProjects);
  const projects = local ? folders : listedProjects;
  const [error, setError] = useState<string | null>(null);
  const addFolder = async () => {
    setError(null);
    try {
      const added = await addFolderFromComputer(projects);
      if (added) onChange(added.id);
    } catch (reason) { setError(reason instanceof Error ? reason.message : t("Klasör eklenemedi.")); }
  };
  const selected = projects.find((project) => project.id === value);
  return <><DropdownMenu>
    <DropdownMenuTrigger asChild>
      <button aria-label={t("Proje seç")} className={`flex w-full items-center justify-between ${agentControlClassName()}`} type="button">
        <span className="truncate">{selected?.name ?? t("Proje seç")}</span>
        <ChevronDown aria-hidden="true" className="size-3.5 shrink-0 text-muted-foreground" />
      </button>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="start" className="max-h-[min(60vh,420px)] w-[min(360px,calc(100vw-48px))] overflow-y-auto border border-panel-border bg-surface-raised p-1 text-foreground">
      {projects.map((project) => <DropdownMenuItem className="h-9 gap-2 text-[13px]" key={project.id} onSelect={() => onChange(project.id)}>
        <span className="min-w-0 flex-1 truncate">{project.name}</span>
        {value === project.id && <Check aria-label={t("Seçili")} className="size-3.5 text-success" />}
      </DropdownMenuItem>)}
      {local ? <DropdownMenuItem className="h-9 text-[13px]" onSelect={() => { void addFolder(); }}>{t("Bilgisayardan klasör seç")}</DropdownMenuItem>
        : projects.length === 0 && <p className="px-2 py-2 text-[12px] text-muted-foreground">{t("Bu sunucuda eklenmiş klasör yok.")}</p>}
    </DropdownMenuContent>
  </DropdownMenu>
  {error && <p className="mt-2 text-[12px] text-error" role="alert">{error}</p>}</>;
}

export function AutomationGeneralFields({ form, projects, localFolders, agents, providers, accounts, catalog, openAccountSettings, description, drafting, legacyNoTarget = false, legacySingle = false, onChange, onTargetChange, onDescriptionChange, onDraft }: {
  form: AutomationForm;
  projects: Project[];
  localFolders: boolean;
  agents: AdminAgent[];
  providers: Provider[];
  accounts: AccountStatus[];
  catalog: ModelPickerCatalog;
  openAccountSettings: () => void;
  description: string;
  drafting: boolean;
  legacyNoTarget?: boolean;
  legacySingle?: boolean;
  onChange: (form: AutomationForm) => void;
  onTargetChange: (target: AutomationTarget) => void;
  onDescriptionChange: (value: string) => void;
  onDraft: () => void;
}) {
  const targetStatus = automationAgentTargetStatus(form.target, agents);
  return <div className="grid max-w-[760px] gap-5">
    <section className="rounded-lg border border-[var(--customize-border)] glass-surface p-3">
      <AgentField label={t("Anlat, formu biz dolduralım")} mode="group"><div className="flex items-start gap-2"><Sparkles aria-hidden="true" className="mt-2 size-4 shrink-0 text-muted-foreground" /><textarea aria-label={t("Otomasyon tarifi")} className="min-h-14 min-w-0 flex-1 resize-none bg-transparent py-1 text-[13px] leading-5 text-foreground outline-none placeholder:text-[var(--customize-hint)]" onChange={(event) => onDescriptionChange(event.target.value)} placeholder={t("Hafta içi her sabah 9'da açık işleri tara, bana önem sırasıyla kısa briefing yaz")} rows={2} value={description} /><button className="mt-1 inline-flex h-8 shrink-0 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] text-foreground hover:bg-white/5 disabled:cursor-not-allowed disabled:opacity-50" disabled={drafting || !description.trim()} onClick={onDraft} type="button">{drafting ? <LoaderCircle aria-hidden="true" className="size-3 animate-spin" /> : <WandSparkles aria-hidden="true" className="size-3" />}{drafting ? t("Hazırlanıyor…") : t("Taslak çıkar")}</button></div></AgentField>
      <p className="m-0 mt-2 pl-6 text-[12px] text-[var(--customize-hint)]">{t("Taslak formu doldurur; kaydetmeden önce gözden geçirirsin.")}</p>
    </section>
    <div className="grid gap-4 md:grid-cols-2">
      <AgentField label={t("Ad")}><input autoComplete="off" className={agentControlClassName()} maxLength={120} onChange={(event) => onChange({ ...form, name: event.target.value })} placeholder={t("Otomasyon adı")} value={form.name} /></AgentField>
      <div className="min-w-0">
        <AgentField label={<span className="flex items-center gap-2">{t("Çalıştıran")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("bot ya da model")}</span></span>}>
          <AutomationTargetSelect accounts={accounts} agents={agents} catalog={catalog} emptyLabel={legacyNoTarget ? t("Hedef yok (eski rutin)") : undefined} onChange={onTargetChange} onOpenSettings={openAccountSettings} providers={providers} triggerClassName={`w-full ${agentControlClassName()} gap-2 text-left`} value={form.target} />
        </AgentField>
        {targetStatus && <span className="mt-1 block text-[12px] font-normal text-warning" role="alert">{targetStatus.message}</span>}
      </div>
      {legacySingle
        ? <p className="m-0 self-center text-[12px] text-[var(--customize-hint)]">{t("Eski rutin — proje ve hedef için bir bot seç")}</p>
        : <AgentField label={<span className="flex items-center gap-2">{t("Proje")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("zorunlu")}</span></span>}><ProjectSelect local={localFolders} onChange={(projectId) => onChange({ ...form, projectId })} projects={projects} value={form.projectId} /></AgentField>}
      <div className="flex items-center justify-between rounded-md border border-[var(--customize-border)] glass-surface px-3 py-2"><div><p className="m-0 text-[13px] text-foreground">{t("Etkin")}</p><p className="m-0 mt-0.5 text-[12px] text-[var(--customize-hint)]">{t("Kapalı otomasyon tetiklenmez ve elle de çalıştırılamaz.")}</p></div><EnabledToggle value={form.enabled} onChange={(enabled) => onChange({ ...form, enabled })} /></div>
    </div>
    <AgentField label={<span className="flex items-center gap-2">{t("Görev")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("her çalışmada bota verilen talimat")}</span></span>}><textarea className={`${agentControlClassName()} min-h-32 resize-none py-2.5 leading-5`} onChange={(event) => onChange({ ...form, prompt: event.target.value })} placeholder={t("Her tetiklendiğinde bot ne yapsın?")} rows={5} value={form.prompt} /></AgentField>
  </div>;
}
