import { useMemo, useState } from "react";
import { Search, X } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { ROOM_BRANDS } from "@/components/app/group-brand-data";
import { AgentField, AgentMore, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import { Spinner } from "@/components/ui/spinner";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { useBotEnvironment } from "@/components/app/customize/bot-environment";
import { useVaultScopes } from "@/hooks/use-vault-scopes";
import { agentFor, rawBrandForAgent } from "@/lib/brand-agent";
import { t } from "@amadeus/chat-core/i18n";

const AGENT_TYPES = [["orchestrator", t("Yönetici: işi dağıtır")], ["specialist", t("Uzman")], ["worker", t("İşçi: verileni yapar")], ["utility", t("Yardımcı")]];
const WORKSPACE_MODES = [
  ["none", t("Klasörü yok")], ["shared", t("Sohbetle aynı klasör")], ["isolated_worktree", t("Kendi kopyası")],
  ["temporary", t("Geçici klasör")], ["read_only", t("Yalnız okur")],
];
// Only "none" is enforced (read-only Memory); "propose" still writes like "direct".
const MEMORY_WRITE_POLICIES = [["none", t("Yalnız okur")], ["propose", t("Önerir")], ["direct", t("Kendisi yazar")]];

function toggle(values: string[], value: string): string[] {
  return values.includes(value) ? values.filter((item) => item !== value) : [...values, value];
}

function DeclarationFields({ form, onChange }: { form: AgentForm; onChange: (form: AgentForm) => void }) {
  const vaultScopes = useVaultScopes(useBotEnvironment().env);
  const scopeOptions = [...new Set([...vaultScopes.scopes, ...form.memoryReadScopes])];

  return <section className="grid gap-4">
    <div><h3 className="text-[13px] font-medium text-foreground">{t("Bota söylenenler")}</h3><p className="mt-1 text-[13px] text-muted-foreground">{t("Bota yalnız bilgi olarak verilir. Gerçekten kısıtlayan tek seçenek: Bellek yazma · Yalnız okur.")}</p></div>
    <div className="grid gap-4 sm:grid-cols-3">
      <AgentField label={t("Rol türü")}><select className={agentControlClassName()} onChange={(event) => onChange({ ...form, agentType: event.target.value })} value={form.agentType}><option value="">{t("Belirtilmemiş")}</option>{AGENT_TYPES.map(([type, label]) => <option key={type} value={type}>{label}</option>)}</select></AgentField>
      <AgentField label={t("Çalıştığı yer")}><select className={agentControlClassName()} onChange={(event) => onChange({ ...form, workspaceMode: event.target.value })} value={form.workspaceMode}><option value="">{t("Belirtilmemiş")}</option>{WORKSPACE_MODES.map(([mode, label]) => <option key={mode} value={mode}>{label}</option>)}</select></AgentField>
      <AgentField label={t("Bellek yazma")}><select className={agentControlClassName()} onChange={(event) => onChange({ ...form, memoryWritePolicy: event.target.value })} value={form.memoryWritePolicy}><option value="">{t("Belirtilmemiş")}</option>{MEMORY_WRITE_POLICIES.map(([policy, label]) => <option key={policy} value={policy}>{label}</option>)}</select></AgentField>
    </div>
    <AgentField label={t("Okuyabildiği not klasörleri")} mode="group">
      <div className="flex min-h-9 flex-wrap items-center gap-4 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2">
        {scopeOptions.map((scope) => {
          const missing = !vaultScopes.loading && !vaultScopes.error && !vaultScopes.scopes.includes(scope);
          return <label className="flex items-center gap-2 text-[13px] font-normal text-foreground" key={scope}>
            <input checked={form.memoryReadScopes.includes(scope)} className="size-4 accent-[var(--customize-accent)]" onChange={() => onChange({ ...form, memoryReadScopes: toggle(form.memoryReadScopes, scope) })} type="checkbox" />
            {scope}{missing && <span className="text-[var(--customize-hint)]">{t("not klasöründe yok")}</span>}
          </label>;
        })}
      </div>
      <p className="text-[12px] font-normal text-muted-foreground">{t("Hiçbiri seçili değilse bütün notlar okunur")}</p>
      {vaultScopes.loading && <Spinner aria-label={t("Not klasörleri yükleniyor")} />}
      {vaultScopes.error && <p className="text-[12px] font-normal text-error" role="alert">{t("Not klasörleri yüklenemedi.")}</p>}
    </AgentField>
  </section>;
}

function AllowedAgentChips({ ids, agents, ownId, onRemove }: { ids: string[]; agents: AdminAgent[]; ownId: string; onRemove: (id: string) => void }) {
  if (ids.length === 0) return null;
  return <div className="flex min-h-10 flex-wrap items-center gap-2 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-2 py-1.5">
    {ids.map((id) => {
      const agent = agentFor(agents, id);
      const label = agent.name;
      return <span className="inline-flex h-8 items-center gap-1.5 rounded-lg bg-[var(--customize-selected)] pl-1 pr-1.5 text-[13px] text-foreground" key={id}>
        <AgentAvatar agent={agent} size={20} />{label}
        <button aria-label={t("{label} iş verme iznini kaldır", { label })} className="text-muted-foreground hover:text-foreground" onClick={() => onRemove(id)} type="button"><X aria-hidden="true" size={12} /></button>
        {id === ownId && <span className="sr-only">{t("Kaydedince çıkarılacak: bot kendine iş veremez")}</span>}
      </span>;
    })}
  </div>;
}

function AgentSearchSelect({ agents, selected, ownId, onAdd }: { agents: AdminAgent[]; selected: string[]; ownId: string; onAdd: (id: string) => void }) {
  const [query, setQuery] = useState("");
  const [open, setOpen] = useState(false);
  const available = useMemo(() => [...agents, ...ROOM_BRANDS.map(({ id }) => agentFor(agents, id))]
    .filter((agent) => agent.id !== ownId && !selected.includes(agent.id) && !agent.disabled)
    .filter((agent) => `${agent.name} ${agent.id} ${rawBrandForAgent(agent) ? t("marka") : ""}`.toLocaleLowerCase("tr-TR").includes(query.trim().toLocaleLowerCase("tr-TR"))), [agents, ownId, query, selected]);
  return <div className="relative">
    <div className="relative">
      <Search aria-hidden="true" className="absolute top-1/2 left-3 size-4 -translate-y-1/2 text-[var(--customize-hint)]" />
      <input aria-label={t("Bot ekle")} aria-expanded={open} className="h-10 w-full rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] pl-9 pr-3 text-[13px] text-foreground outline-none placeholder:text-[var(--customize-hint)] focus:border-ring" onBlur={() => window.setTimeout(() => setOpen(false), 120)} onChange={(event) => { setQuery(event.target.value); setOpen(true); }} onFocus={() => setOpen(true)} onKeyDown={(event) => { if (event.key === "Enter") event.preventDefault(); }} placeholder={t("Bot ekle… · boş = hepsi")} value={query} />
    </div>
    {open && <div className="absolute top-full z-20 mt-1 max-h-52 w-full overflow-y-auto rounded-lg border border-[var(--customize-border)] bg-[var(--customize-panel)] p-1 shadow-xl">
      {available.length === 0 ? <p className="px-3 py-2 text-[13px] text-muted-foreground">{agents.length <= 1 ? t("Başka bot yok.") : t("Eşleşen bot yok.")}</p>
        : available.map((agent) => <button className="flex h-9 w-full items-center gap-2 rounded-md px-2 text-left text-[13px] text-foreground hover:bg-[var(--customize-selected)]" key={agent.id} onMouseDown={(event) => event.preventDefault()} onClick={() => { onAdd(agent.id); setQuery(""); setOpen(false); }} type="button"><AgentAvatar agent={agent} size={20} /><span className="min-w-0 flex-1 truncate">{agent.name}</span><span className="max-w-32 truncate font-mono text-[12px] text-[var(--customize-hint)]">{agent.id}</span></button>)}
    </div>}
  </div>;
}

function DelegationSection({ agents, form, onChange }: { agents: AdminAgent[]; form: AgentForm; onChange: (form: AgentForm) => void }) {
  const ownId = form.id.trim();
  const selected = form.delegationAllowedAgents;
  const remove = (id: string) => onChange({ ...form, delegationAllowedAgents: selected.filter((item) => item !== id) });
  return <section className="grid gap-4">
    <div className="flex items-center justify-between">
      <div><h3 className="text-[13px] font-medium text-foreground">{t("Başka botlara iş verme")}</h3><p className="mt-1 text-[13px] text-muted-foreground">{t("Açıkken bu bot, işin bir parçasını başka bir bota verebilir.")}</p></div>
      <button aria-checked={form.delegationEnabled} aria-label={t("Başka botlara iş verme")} className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${form.delegationEnabled ? "bg-[var(--customize-accent)]" : "bg-[var(--customize-selected)]"}`} onClick={() => onChange({ ...form, delegationEnabled: !form.delegationEnabled })} role="switch" type="button"><span className={`absolute top-0.5 size-4 rounded-full bg-[var(--customize-primary-ink)] transition-transform ${form.delegationEnabled ? "left-[18px]" : "left-0.5"}`} /></button>
    </div>
    {(form.delegationEnabled || selected.includes(ownId)) && <>
      <AgentField gapClassName="gap-4" label={t("İzinli botlar")} mode="group">
        <AllowedAgentChips agents={agents} ids={selected} onRemove={remove} ownId={ownId} />
        <AgentSearchSelect agents={agents} onAdd={(id) => onChange({ ...form, delegationAllowedAgents: [...selected, id] })} ownId={ownId} selected={selected} />
      </AgentField>
      <p className="text-[12px] leading-4 text-[var(--customize-hint)]">{t("Liste boşsa bot herkese iş verebilir; doluysa yalnız listedekilere. Bot kendine iş veremez. Botsuz Claude ve Codex de listeye eklenebilir.")}</p>
    </>}
  </section>;
}

// Enforced by the gateway, not declared to the model, so it sits outside "Beyanlar".
function MemoryIsolationSection({ form, onChange }: { form: AgentForm; onChange: (form: AgentForm) => void }) {
  return <section className="flex items-center justify-between gap-4">
    <div><h3 className="text-[13px] font-medium text-foreground">{t("Yalıtılmış bellek")}</h3><p className="mt-1 text-[13px] text-muted-foreground">{t("Ortak belleği görmez ve ona yazamaz. Kendi belleği ve projenin belleği açık kalır. Başka botların sohbet geçmişinde arayamaz; kendi geçmişi de onların aramasına girmez.")}</p></div>
    <button aria-checked={form.memoryIsolated} aria-label={t("Yalıtılmış bellek")} className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${form.memoryIsolated ? "bg-[var(--customize-accent)]" : "bg-[var(--customize-selected)]"}`} onClick={() => onChange({ ...form, memoryIsolated: !form.memoryIsolated })} role="switch" type="button"><span className={`absolute top-0.5 size-4 rounded-full bg-[var(--customize-primary-ink)] transition-transform ${form.memoryIsolated ? "left-[18px]" : "left-0.5"}`} /></button>
  </section>;
}

export function AgentPolicyStep({ form, agents, onChange }: {
  form: AgentForm;
  agents: AdminAgent[];
  onChange: (form: AgentForm) => void;
}) {
  return <div className="grid gap-7">
    <DelegationSection agents={agents} form={form} onChange={onChange} />
    <AgentMore changed={form.memoryIsolated || form.memoryReadScopes.length > 0 || Boolean(form.agentType || form.workspaceMode || form.memoryWritePolicy)} title={t("Bellek, notlar ve rol")}>
      <MemoryIsolationSection form={form} onChange={onChange} />
      <DeclarationFields form={form} onChange={onChange} />
    </AgentMore>
  </div>;
}
