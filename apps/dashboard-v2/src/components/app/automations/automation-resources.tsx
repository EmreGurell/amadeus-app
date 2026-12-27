import { Brain, CircleCheck } from "@/components/icons";
import { type ReactNode } from "react";
import { DiscordLogoIcon, GmailLogoIcon } from "@/components/app/icons";
import { BrandLogo } from "@/components/app/customize/mcp-icon";
import { brandOf } from "@/lib/brand";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import { AgentAvatar } from "@/components/app/agent-avatar";
import type { DashboardSkill, RoutineSource } from "@/lib/api";
import { AgentNotice } from "@/components/app/customize/agent-dialog-ui";
import { DISCORD_ACCOUNT_SKILL_ID, discordDeliveryDisabled, discordDeliveryUnavailableMessage, removeConnectorDestination, selectableDeliverySkillIds, sourcesForAutomation, unsupportedDeliveryTargets, type AutomationDiscordStatus, type AutomationForm } from "./automation-form";
import { describeAutomationSource } from "./automation-format";
import { GMAIL_ACCOUNT_SKILL_ID } from "./automation-form";
import { t } from "@amadeus/chat-core/i18n";

const ICON_SIZE = 18;

export function AutomationSkillIcon({ skill, size = ICON_SIZE }: { skill: DashboardSkill | { id: string; name: string; connection?: DashboardSkill["connection"] }; size?: number }) {
  const brand = brandOf(skill.name, skill.connection?.url) ?? brandOf(skill.id);
  return brand ? <BrandLogo brand={brand} size={size} /> : null;
}

function CheckRow({ label, description, checked, disabled = false, icon, onChange }: {
  label: string;
  description?: string;
  checked: boolean;
  disabled?: boolean;
  icon?: ReactNode;
  onChange: () => void;
}) {
  return <label className={`flex min-h-11 items-center gap-2.5 rounded-md px-1 py-1 ${disabled ? "opacity-60" : "hover:bg-white/[0.025]"}`}>
    <input aria-label={label} checked={checked} className="size-4 shrink-0 accent-[var(--customize-accent)]" disabled={disabled} onChange={onChange} type="checkbox" />
    <span className="flex size-5 shrink-0 items-center justify-center">{icon}</span>
    <span className="min-w-0 flex-1"><span className="block text-[13px] text-foreground">{label}</span>{description && <span className="block text-[12px] text-[var(--customize-hint)]">{description}</span>}</span>
  </label>;
}

function sourceKey(source: RoutineSource): string {
  if (source.type === "open_work") return "open_work";
  if (source.type === "memory") return `memory:${source.scope}`;
  return `skill:${source.skill_id}`;
}

function parseSourceKey(key: string): RoutineSource | null {
  if (key === "open_work") return { type: "open_work" };
  if (key.startsWith("memory:")) return { type: "memory", scope: key.slice(7) };
  if (key.startsWith("skill:")) return { type: "skill", skill_id: key.slice(6) };
  return null;
}

function isSourceSelected(sources: RoutineSource[], key: string): boolean {
  return sources.some((source) => sourceKey(source) === key);
}

function sourceRowIcon(source: RoutineSource, skills: DashboardSkill[]): ReactNode {
  if (source.type === "open_work") return <CircleCheck aria-hidden="true" className="size-[17px] text-muted-foreground" />;
  if (source.type === "memory") return <Brain aria-hidden="true" className="size-[17px] text-muted-foreground" />;
  const skill = skills.find((row) => row.id === source.skill_id);
  return skill ? <AutomationSkillIcon skill={skill} /> : source.skill_id === GMAIL_ACCOUNT_SKILL_ID ? <GmailLogoIcon size={ICON_SIZE} /> : null;
}

function allRuleSourceRows(agent: AdminAgent, selected: RoutineSource[], allowedSkills: DashboardSkill[], allowedSkillIds: readonly string[]): Array<{ source: RoutineSource; available: boolean }> {
  const rows: Array<{ source: RoutineSource; available: boolean }> = [
    { source: { type: "open_work" }, available: true },
    ...agent.memory_read_scopes.map((scope) => ({ source: { type: "memory", scope } as RoutineSource, available: true })),
    ...allowedSkills.map((skill) => ({ source: { type: "skill", skill_id: skill.id } as RoutineSource, available: true })),
  ];
  for (const source of selected) {
    if (rows.some((row) => sourceKey(row.source) === sourceKey(source))) continue;
    rows.push({
      source,
      available: source.type === "skill" && allowedSkillIds.includes(source.skill_id),
    });
  }
  return rows;
}

function toggleSource(sources: RoutineSource[], key: string): RoutineSource[] {
  return isSourceSelected(sources, key)
    ? sources.filter((source) => sourceKey(source) !== key)
    : [...sources, ...(parseSourceKey(key) ? [parseSourceKey(key) as RoutineSource] : [])];
}

function SourcesSection({ agent, skills, knownSkills, allowedSkillIds, form, onChange }: { agent: AdminAgent; skills: DashboardSkill[]; knownSkills: DashboardSkill[]; allowedSkillIds: readonly string[]; form: AutomationForm; onChange: (form: AutomationForm) => void }) {
  const selected = sourcesForAutomation(form);
  const requiredTriggerSkill = form.trigger.type === "event" || form.trigger.type === "status" ? form.trigger.source_skill_id : "";
  const rows = allRuleSourceRows(agent, selected, skills, allowedSkillIds);
  return <section className="grid gap-1" aria-label={t("Kaynaklar")}>
    <div className="mb-1"><h3 className="m-0 text-[13px] font-medium">{t("Kaynaklar")}</h3><p className="m-0 mt-1 text-[12px] text-[var(--customize-hint)]">{t("Botun izinli kaynakları otomasyona eklenir.")}</p></div>
    {rows.map(({ source, available }) => {
      const key = sourceKey(source);
      const selectedNow = isSourceSelected(selected, key);
      const label = describeAutomationSource(source, (id) => knownSkills.find((skill) => skill.id === id)?.name ?? id);
      const locked = source.type === "skill" && source.skill_id === requiredTriggerSkill;
      return <CheckRow key={key} checked={selectedNow} disabled={locked} icon={sourceRowIcon(source, knownSkills)} label={label} description={available ? source.type === "memory" ? t("Bellek") : source.type === "skill" ? t("Beceri") : t("Görev kartları ve açık işler") : t("Artık botun izinli kaynakları arasında değil")} onChange={() => onChange({ ...form, sources: toggleSource(form.sources, key) })} />;
    })}
    {rows.length === 1 && agent.memory_read_scopes.length === 0 && skills.length === 0 && <p className="m-0 px-1 py-2 text-[12px] text-muted-foreground">{t("Bu botun ek izinli kaynağı yok.")}</p>}
  </section>;
}

function DeliveryTargetInputs({ skillId, skillName, destinations, showDeliveryErrors, onChange }: {
  skillId: string;
  skillName: string;
  destinations: string[];
  showDeliveryErrors: boolean;
  onChange: (destinations: string[]) => void;
}) {
  const enabled = destinations.some((value) => value.length > 0);
  const missingTarget = showDeliveryErrors && enabled && !destinations.some((value) => value.trim().length > 0);
  return <div className="grid gap-1">
    {destinations.map((destination, index) => <div className="grid gap-1" key={`${skillId}-${index}`}>
      <div className="ml-[30px] flex items-center gap-2">
        <input aria-invalid={missingTarget || undefined} aria-label={t("{skillName} teslim hedefi{part}", { skillName, part: index ? ` ${index + 1}` : "" })} className="h-8 min-w-0 flex-1 rounded-md border border-[var(--customize-border)] bg-[var(--customize-input)] px-2 font-mono text-[12px] text-foreground placeholder:text-[var(--customize-hint)]" data-delivery-error={missingTarget ? "true" : undefined} onChange={(event) => { const next = [...destinations]; next[index] = !event.target.value && enabled ? " " : event.target.value; onChange(next); }} placeholder={t("{skillName} hedefi", { skillName })} value={destination.trim()} />
        {index > 0 && <button aria-label={t("{skillName} hedefini sil", { skillName })} className="text-[12px] text-muted-foreground hover:text-foreground" onClick={() => onChange(destinations.filter((_, itemIndex) => itemIndex !== index))} type="button">{t("Sil")}</button>}
      </div>
      {missingTarget && <p className="m-0 ml-[30px] text-[12px] text-error" role="alert">{t("Teslim hedefi boş olamaz.")}</p>}
    </div>)}
    <button className="ml-[30px] justify-self-start text-left text-[12px] text-muted-foreground hover:text-foreground" onClick={() => onChange([...destinations, ""])} type="button">{t("+ hedef ekle")}</button>
  </div>;
}

function UnsupportedDeliveryRows({ form, knownSkills, onChange }: { form: AutomationForm; knownSkills: DashboardSkill[]; onChange: (form: AutomationForm) => void }) {
  const entries = unsupportedDeliveryTargets(form);
  if (entries.length === 0) return null;
  return <div aria-label={t("Desteklenmeyen teslim hedefleri")} className="grid gap-2 border-t border-[var(--customize-divider)] pt-3">
    {entries.map(({ skill_id: skillId, destination }, index) => {
      const skill = knownSkills.find((row) => row.id === skillId);
      const name = skill?.name ?? skillId;
      return <div aria-label={t("{name} teslim hedefi (salt okunur)", { name })} className="rounded-md border border-[var(--customize-border)] px-3 py-2" key={`${skillId}-${index}`} role="group">
        <div className="flex items-center gap-2 text-[12px] text-muted-foreground">{skill ? <AutomationSkillIcon skill={skill} size={16} /> : null}<span className="min-w-0 flex-1 truncate">{name} · {destination.trim() || "—"}</span><button aria-label={t("{name} teslim hedefini kaldır", { name })} className="shrink-0 text-[12px] hover:text-foreground" onClick={() => onChange(removeConnectorDestination(form, skillId, index))} type="button">{t("Kaldır")}</button></div>
        <p className="m-0 mt-1 text-[12px] text-warning">{form.target?.kind === "agent" ? t("Bu hedefe gönderim desteklenmiyor.") : t("Bir bağlantıya teslim için belirli bir bot seçilmeli.")}</p>
      </div>;
    })}
  </div>;
}

function UnavailableDiscordRows({ form, onChange, message }: { form: AutomationForm; onChange: (form: AutomationForm) => void; message: string }) {
  const destinations = form.connectorDestinations[DISCORD_ACCOUNT_SKILL_ID] ?? [];
  return destinations.map((destination, index) => <div aria-label={t("Discord teslim hedefi (salt okunur)")} className="rounded-md border border-[var(--customize-border)] px-3 py-2" key={`discord-unavailable-${index}`} role="group">
    <div className="flex items-center gap-2 text-[12px] text-muted-foreground"><DiscordLogoIcon size={16} /><span className="min-w-0 flex-1 truncate">{t("Discord · {destination}", { destination: destination.trim() || "—" })}</span><button aria-label={t("Discord teslim hedefini kaldır")} className="shrink-0 text-[12px] hover:text-foreground" onClick={() => onChange(removeConnectorDestination(form, DISCORD_ACCOUNT_SKILL_ID, index))} type="button">{t("Kaldır")}</button></div>
    <p className="m-0 mt-1 text-[12px] text-warning">{message}</p>
  </div>);
}

function DeliverySection({ agent, skills, knownSkills, form, onChange, showDeliveryErrors, discordStatus }: { agent: AdminAgent; skills: DashboardSkill[]; knownSkills: DashboardSkill[]; form: AutomationForm; onChange: (form: AutomationForm) => void; showDeliveryErrors: boolean; discordStatus: AutomationDiscordStatus }) {
  const updateDestinations = (skillId: string, destinations: string[]) => onChange({ ...form, connectorDestinations: { ...form.connectorDestinations, [skillId]: destinations } });
  const connectorIds = selectableDeliverySkillIds(skills, form).filter((id) => id !== DISCORD_ACCOUNT_SKILL_ID);
  const discordDestinations = form.connectorDestinations[DISCORD_ACCOUNT_SKILL_ID] ?? [""];
  const discordEnabled = discordDestinations.some((value) => value.length > 0);
  const discordUnavailableMessage = discordDeliveryUnavailableMessage(discordStatus);
  return <section className="grid gap-1 border-t border-[var(--customize-divider)] pt-5" aria-label={t("Teslimat")}>
    <div className="mb-1"><h3 className="m-0 text-[13px] font-medium">{t("Teslim")}</h3><p className="m-0 mt-1 text-[12px] text-[var(--customize-hint)]">{t("Sonuç nereye yazılsın? Gönderilemezse çalışma başarılı sayılmaz.")}</p></div>
    <CheckRow checked={form.agentChat} icon={<AgentAvatar agent={agent} size={18} />} label={t("Bot sohbetinde göster")} description={t("Bot sohbetine yeni mesaj olarak düşer")} onChange={() => onChange({ ...form, agentChat: !form.agentChat })} />
    <div className="grid gap-1 rounded-md px-1 py-1">
      <div className="flex min-h-11 items-center gap-2.5">
        <input aria-label={t("Discord teslimatı")} checked={discordEnabled} className="size-4 shrink-0 accent-[var(--customize-accent)]" disabled={discordDeliveryDisabled(discordStatus)} onChange={() => updateDestinations(DISCORD_ACCOUNT_SKILL_ID, discordEnabled ? [""] : [" "])} type="checkbox" />
        <span className="flex size-5 shrink-0 items-center justify-center"><DiscordLogoIcon size={ICON_SIZE} /></span>
        <span className="min-w-0 flex-1 text-[13px] text-foreground">{t("Discord")}{" "}<span className="text-[12px] text-[var(--customize-hint)]">{t("kanal numarası")}</span></span>
      </div>
      {discordUnavailableMessage && <p className="m-0 ml-[30px] text-[12px] text-warning">{discordUnavailableMessage}</p>}
      {discordStatus === "connected"
        ? <DeliveryTargetInputs destinations={discordDestinations} onChange={(destinations) => updateDestinations(DISCORD_ACCOUNT_SKILL_ID, destinations)} showDeliveryErrors={showDeliveryErrors} skillId={DISCORD_ACCOUNT_SKILL_ID} skillName="Discord" />
        : <UnavailableDiscordRows form={form} message={discordUnavailableMessage ?? t("Discord kullanılamıyor.")} onChange={onChange} />}
    </div>
    {connectorIds.map((skillId) => {
      const skill = knownSkills.find((row) => row.id === skillId) ?? skills.find((row) => row.id === skillId);
      const name = skill?.name ?? skillId;
      const permitted = skills.some((row) => row.id === skillId);
      const destinations = form.connectorDestinations[skillId] ?? [""];
      const enabled = destinations.some((value) => value.length > 0);
      return <div className="flex min-w-0 flex-col gap-1 rounded-md px-1 py-1" key={skillId}>
        <div className="flex items-center gap-2.5"><input aria-label={t("{name} teslimatı", { name })} checked={enabled} className="size-4 shrink-0 accent-[var(--customize-accent)]" onChange={() => updateDestinations(skillId, enabled ? [""] : [" "])} type="checkbox" /><span className="flex size-5 shrink-0 items-center justify-center">{skill ? <AutomationSkillIcon skill={skill} /> : null}</span><span className="min-w-0 flex-1 truncate text-[13px] text-foreground">{name}</span>{!permitted && <span className="text-[12px] text-warning">{t("izin yok")}</span>}</div>
        <DeliveryTargetInputs destinations={destinations} onChange={(next) => updateDestinations(skillId, next)} showDeliveryErrors={showDeliveryErrors} skillId={skillId} skillName={name} />
      </div>;
    })}
    <UnsupportedDeliveryRows form={form} knownSkills={knownSkills} onChange={onChange} />
  </section>;
}

export function AutomationResources({ agent, skills, knownSkills = skills, allowedSkillIds, form, onChange, showDeliveryErrors = false, discordStatus = "loading" }: { agent?: AdminAgent; skills: DashboardSkill[]; knownSkills?: DashboardSkill[]; allowedSkillIds?: readonly string[]; form: AutomationForm; onChange: (form: AutomationForm) => void; showDeliveryErrors?: boolean; discordStatus?: AutomationDiscordStatus }) {
  if (form.target?.kind === "brand") return <div className="grid max-w-[720px] gap-4"><AgentNotice>{t("Marka hedefinde kaynak ve connector teslimatı desteklenmiyor. Kayıtlı connector hedeflerini kaldırabilirsin.")}</AgentNotice><UnsupportedDeliveryRows form={form} knownSkills={knownSkills} onChange={onChange} /></div>;
  if (!agent) return <div className="grid max-w-[720px] gap-4"><AgentNotice warning>{t("Botun kaynak izinleri alınamadı.")}</AgentNotice><UnsupportedDeliveryRows form={form} knownSkills={knownSkills} onChange={onChange} /></div>;
  return <div className="grid max-w-[720px] gap-5"><SourcesSection agent={agent} skills={skills} knownSkills={knownSkills} allowedSkillIds={allowedSkillIds ?? skills.map((skill) => skill.id)} form={form} onChange={onChange} /><DeliverySection agent={agent} skills={skills} knownSkills={knownSkills} form={form} onChange={onChange} showDeliveryErrors={showDeliveryErrors} discordStatus={discordStatus} /></div>;
}
