import { CalendarClock, Clock3, Mail, Radio } from "@/components/icons";
import { AgentField, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import type { DashboardSkill, RuleTriggerConfig, RuleWeekday } from "@/lib/api";
import { automationEventOptions, automationEventSourceOptions, automationScheduleChanged, automationTriggerSourceOptions, GMAIL_ACCOUNT_SKILL_ID, gmailSourceUnavailableReason, type AutomationGmailStatus } from "./automation-form";
import { selectIfChanged } from "./automation-selection";
import { selectAutomationScheduleKind, selectAutomationTriggerMode, type AutomationTriggerHistory, type AutomationTriggerMode } from "./automation-trigger-state";
import type { AutomationTarget } from "./automation-types";
import { t } from "@amadeus/chat-core/i18n";

const WEEKDAYS: { id: RuleWeekday; label: string }[] = [
  { id: "mon", label: t("Pzt") }, { id: "tue", label: t("Sal") }, { id: "wed", label: t("Çar") },
  { id: "thu", label: t("Per") }, { id: "fri", label: t("Cum") }, { id: "sat", label: t("Cmt") }, { id: "sun", label: t("Paz") },
];
const SCHEDULE_KINDS = [
  { id: "daily", label: t("Her gün") }, { id: "weekly", label: t("Haftalık") },
  { id: "interval", label: t("Aralıklı") }, { id: "once", label: t("Tek sefer") },
] as const;

type AutomationSkillOption = Pick<DashboardSkill, "id" | "name">;

function localDateTime(value: string): string {
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "";
  const local = new Date(date.getTime() - date.getTimezoneOffset() * 60_000);
  return local.toISOString().slice(0, 16);
}

function isoDateTime(value: string): string {
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? "" : date.toISOString();
}

function filtersFor(value: RuleTriggerConfig): { sender?: string; subject_contains?: string } {
  return value.type === "event" || value.type === "status" ? value.filters ?? {} : {};
}

function updateFilters(trigger: Extract<RuleTriggerConfig, { type: "event" | "status" }>, field: "sender" | "subject_contains", value: string): RuleTriggerConfig {
  const next = { ...(trigger.filters ?? {}), [field]: value.trim() || undefined };
  const filters = Object.fromEntries(Object.entries(next).filter(([, item]) => Boolean(item))) as NonNullable<typeof trigger.filters>;
  return { ...trigger, filters: Object.keys(filters).length ? filters : undefined };
}

function TimezoneInfo({ savedTimezone, scheduleWillUseMachine }: { savedTimezone?: string; scheduleWillUseMachine: boolean }) {
  const machineTimezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const differsFromMachine = Boolean(savedTimezone && savedTimezone !== machineTimezone);
  const displayedTimezone = differsFromMachine && scheduleWillUseMachine ? machineTimezone : savedTimezone ?? machineTimezone;
  return <div className="pb-2 text-[12px] text-muted-foreground">
    <p className="m-0">{t("Saat dilimi: {displayedTimezone}", { displayedTimezone })}</p>
    {differsFromMachine && <p className="m-0 mt-1 text-warning">{scheduleWillUseMachine ? t("Kaydedince bu bilgisayarın saat dilimine ({machineTimezone}) geçecek.", { machineTimezone }) : t("Zamanlamayı değiştirirsen bu bilgisayarın saat dilimine ({machineTimezone}) geçer.", { machineTimezone })}</p>}
  </div>;
}

function modeButtonClass(active: boolean): string {
  return `h-8 rounded-lg px-3 text-[12px] transition-colors ${active ? "bg-white text-[color:var(--settings-background)]" : "text-muted-foreground hover:bg-white/5 hover:text-foreground"}`;
}

function ModeButtons({ value, onChange }: { value: AutomationTriggerMode; onChange: (mode: AutomationTriggerMode) => void }) {
  const modes = [
    { id: "schedule" as const, label: t("Zamanlama"), icon: Clock3 },
    { id: "event" as const, label: t("Olay"), icon: Mail },
    { id: "status" as const, label: t("Durum"), icon: Radio },
  ];
  return <div aria-label={t("Tetikleyici türü")} className="inline-flex rounded-full border border-[var(--customize-border)] bg-[var(--customize-input)] p-0.5" role="group">
    {modes.map(({ id, label, icon: Icon }) => <button aria-pressed={value === id} className={modeButtonClass(value === id)} key={id} onClick={() => selectIfChanged(value, id, () => onChange(id))} type="button"><Icon aria-hidden="true" className="mr-1 inline size-3" />{label}</button>)}
  </div>;
}

function RepeatButtons({ value, onChange }: { value: "daily" | "weekly" | "interval" | "once"; onChange: (kind: "daily" | "weekly" | "interval" | "once") => void }) {
  return <div aria-label={t("Tekrar")} className="inline-flex flex-wrap rounded-full border border-[var(--customize-border)] bg-[var(--customize-input)] p-0.5" role="group">
    {SCHEDULE_KINDS.map((kind) => <button aria-pressed={value === kind.id} className={modeButtonClass(value === kind.id)} key={kind.id} onClick={() => selectIfChanged(value, kind.id, () => onChange(kind.id))} type="button">{kind.label}</button>)}
  </div>;
}

function ScheduleFields({ trigger, history, savedTimezone, scheduleWillUseMachine, onChange }: { trigger: Extract<RuleTriggerConfig, { type: "daily" | "weekly" | "interval" | "once" }>; history: AutomationTriggerHistory; savedTimezone?: string; scheduleWillUseMachine: boolean; onChange: (trigger: RuleTriggerConfig) => void }) {
  const setKind = (type: "daily" | "weekly" | "interval" | "once") => onChange(selectAutomationScheduleKind(history, trigger, type));
  return <div className="grid gap-5">
    <AgentField label={t("Tekrar")} mode="group"><RepeatButtons value={trigger.type} onChange={setKind} /></AgentField>
    {trigger.type === "weekly" && <AgentField label={t("Günler")} mode="group"><div className="flex flex-wrap gap-1.5">{WEEKDAYS.map(({ id, label }) => {
      const selected = trigger.days.includes(id);
      return <button aria-pressed={selected} className={`h-8 min-w-11 rounded-lg border px-3 text-[12px] ${selected ? "border-[var(--customize-accent)] text-[var(--customize-accent)]" : "border-[var(--customize-border)] text-muted-foreground"}`} key={id} onClick={() => onChange({ ...trigger, days: selected ? trigger.days.filter((day) => day !== id) : [...trigger.days, id] })} type="button">{label}</button>;
    })}</div></AgentField>}
    {trigger.type === "interval" && <div className="flex flex-wrap items-end gap-4"><AgentField label={t("Aralık")}><div className="flex items-center gap-2"><input aria-label={t("Aralık dakika")} className={`${agentControlClassName()} w-28 font-mono`} min={5} onChange={(event) => onChange({ ...trigger, every_minutes: Number(event.target.value) })} step={5} type="number" value={trigger.every_minutes} /><span className="text-[12px] text-muted-foreground">{t("dakika")}</span></div></AgentField><TimezoneInfo savedTimezone={savedTimezone} scheduleWillUseMachine={scheduleWillUseMachine} /></div>}
    {(trigger.type === "daily" || trigger.type === "weekly") && <div className="flex flex-wrap items-end gap-4"><AgentField label={t("Saat")}><input aria-label={t("Saat")} className={`${agentControlClassName()} w-40 font-mono`} onChange={(event) => onChange({ ...trigger, at: event.target.value })} type="time" value={trigger.at} /></AgentField><TimezoneInfo savedTimezone={savedTimezone} scheduleWillUseMachine={scheduleWillUseMachine} /></div>}
    {trigger.type === "once" && <div className="flex flex-wrap items-end gap-4"><AgentField label={t("Tarih ve saat")}><input aria-label={t("Tek sefer zamanı")} className={`${agentControlClassName()} w-64 font-mono`} onChange={(event) => onChange({ type: "once", at: isoDateTime(event.target.value) })} type="datetime-local" value={localDateTime(trigger.at)} /></AgentField><TimezoneInfo savedTimezone={savedTimezone} scheduleWillUseMachine={scheduleWillUseMachine} /></div>}
  </div>;
}

function SourceSelect({ label, options, value, helperText, warning = false, onChange }: { label: string; options: Array<AutomationSkillOption & { disabled?: boolean }>; value: string; helperText?: string | null; warning?: boolean; onChange: (id: string) => void }) {
  const selectedValue = options.some((skill) => skill.id === value) ? value : "";
  return <AgentField label={label}><div className="grid gap-1"><select className={agentControlClassName()} onChange={(event) => onChange(event.target.value)} value={selectedValue}><option value="">{t("Kaynak seç")}</option>{options.map((skill) => <option disabled={skill.disabled} key={skill.id} value={skill.id}>{skill.name}</option>)}</select>{helperText && <span className={`text-[12px] font-normal ${warning ? "text-warning" : "text-[var(--customize-hint)]"}`}>{helperText}</span>}</div></AgentField>;
}

function EventFields({ trigger, skills, targetKind, gmailStatus, sourceUnavailable, onChange }: { trigger: Extract<RuleTriggerConfig, { type: "event" }>; skills: AutomationSkillOption[]; targetKind: AutomationTarget["kind"] | null; gmailStatus: AutomationGmailStatus; sourceUnavailable: boolean; onChange: (trigger: RuleTriggerConfig) => void }) {
  const filters = filtersFor(trigger);
  const supportedOptions = automationEventSourceOptions(skills, targetKind, gmailStatus);
  const sourceOptions = trigger.source_skill_id && !supportedOptions.some((skill) => skill.id === trigger.source_skill_id)
    ? [...supportedOptions, { id: trigger.source_skill_id, name: t("{name} (mevcut)", { name: skills.find((skill) => skill.id === trigger.source_skill_id)?.name ?? trigger.source_skill_id }), disabled: true }]
    : supportedOptions;
  const eventOptions = automationEventOptions(trigger.name, targetKind === "agent" && gmailStatus === "connected");
  const selectedEvent = eventOptions.find((option) => option.name === trigger.name);
  const helperText = sourceUnavailable
    ? t("Bu bot bu kaynağa erişemiyor")
    : trigger.source_skill_id === GMAIL_ACCOUNT_SKILL_ID ? gmailSourceUnavailableReason(targetKind, gmailStatus)
    : trigger.source_skill_id && trigger.source_skill_id !== GMAIL_ACCOUNT_SKILL_ID ? t("Kayıtlı kaynak korunuyor; yeni email.received kaynakları Gmail ile sınırlı.")
    : null;
  const change = (field: "sender" | "subject_contains", value: string) => onChange(updateFilters(trigger, field, value));
  const changeName = (name: string) => selectIfChanged(trigger.name, name, () => onChange({ type: "event", name }));
  const changeSource = (id: string) => {
    if (id) onChange({ ...trigger, name: "email.received", source_skill_id: id });
    else {
      const { source_skill_id: _sourceSkillId, filters: _filters, ...unsourced } = trigger;
      onChange(unsourced);
    }
  };
  return <div className="grid gap-4 md:grid-cols-2">
    <AgentField label={t("Olay türü")}><select className={agentControlClassName()} onChange={(event) => changeName(event.target.value)} value={trigger.name}>{eventOptions.map((option) => <option disabled={option.disabled} key={option.name} value={option.name}>{option.label}</option>)}</select></AgentField>
    {selectedEvent?.sourceBacked && <>
      <SourceSelect helperText={helperText} label={t("Kaynak")} options={sourceOptions} value={trigger.source_skill_id ?? ""} warning={sourceUnavailable} onChange={changeSource} />
      {trigger.source_skill_id && <>
        <AgentField label={<span>{t("Gönderen")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("isteğe bağlı")}</span></span>}><input className={agentControlClassName()} onChange={(event) => change("sender", event.target.value)} placeholder="ornek@sirket.com" value={filters.sender ?? ""} /></AgentField>
        <AgentField label={<span>{t("Konu içerir")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("isteğe bağlı")}</span></span>}><input className={agentControlClassName()} onChange={(event) => change("subject_contains", event.target.value)} placeholder="fatura" value={filters.subject_contains ?? ""} /></AgentField>
      </>}
    </>}
  </div>;
}

function StatusFields({ trigger, skills, targetKind, gmailStatus, sourceUnavailable, onChange }: { trigger: Extract<RuleTriggerConfig, { type: "status" }>; skills: AutomationSkillOption[]; targetKind: AutomationTarget["kind"] | null; gmailStatus: AutomationGmailStatus; sourceUnavailable: boolean; onChange: (trigger: RuleTriggerConfig) => void }) {
  const filters = filtersFor(trigger);
  const options = automationTriggerSourceOptions(skills, targetKind, gmailStatus);
  const helperText = sourceUnavailable
    ? t("Bu bot bu kaynağa erişemiyor")
    : trigger.source_skill_id === GMAIL_ACCOUNT_SKILL_ID ? gmailSourceUnavailableReason(targetKind, gmailStatus) : null;
  const change = (field: "sender" | "subject_contains", value: string) => onChange(updateFilters(trigger, field, value));
  return <div className="grid gap-4 md:grid-cols-2"><SourceSelect helperText={helperText} label={t("Kaynak beceri")} options={options} value={trigger.source_skill_id} warning={sourceUnavailable} onChange={(id) => onChange({ ...trigger, name: "email.unread", source_skill_id: id })} /><AgentField label={<span>{t("Gönderen")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("isteğe bağlı")}</span></span>}><input className={agentControlClassName()} onChange={(event) => change("sender", event.target.value)} placeholder="ornek@sirket.com" value={filters.sender ?? ""} /></AgentField><AgentField label={<span>{t("Konu içerir")}{" "}<span className="text-[12px] font-normal text-[var(--customize-hint)]">{t("isteğe bağlı")}</span></span>}><input className={agentControlClassName()} onChange={(event) => change("subject_contains", event.target.value)} placeholder="fatura" value={filters.subject_contains ?? ""} /></AgentField><AgentField label={t("Hatırlatma aralığı")}><div className="flex items-center gap-2"><input aria-label={t("Hatırlatma aralığı dakika")} className={`${agentControlClassName()} w-28 font-mono`} min={5} onChange={(event) => onChange({ ...trigger, every_minutes: Number(event.target.value) })} step={5} type="number" value={trigger.every_minutes} /><span className="text-[12px] text-muted-foreground">{t("dakika")}</span></div></AgentField><label className="flex items-center gap-2 self-end pb-2 text-[13px] text-foreground"><input checked={trigger.remind_while_true} className="size-4 accent-[var(--customize-accent)]" onChange={(event) => onChange({ ...trigger, remind_while_true: event.target.checked })} type="checkbox" />{t("Okunana kadar tekrar hatırlat")}</label></div>;
}

export function AutomationTriggerFields({ trigger, history, skills, targetKind, gmailStatus, savedTimezone, savedTrigger, sourceUnavailable = false, onChange }: { trigger: RuleTriggerConfig; history: AutomationTriggerHistory; skills: AutomationSkillOption[]; targetKind: AutomationTarget["kind"] | null; gmailStatus: AutomationGmailStatus; savedTimezone?: string; savedTrigger?: RuleTriggerConfig; sourceUnavailable?: boolean; onChange: (trigger: RuleTriggerConfig) => void }) {
  const mode: AutomationTriggerMode = trigger.type === "event" ? "event" : trigger.type === "status" ? "status" : "schedule";
  const setMode = (next: AutomationTriggerMode) => onChange(selectAutomationTriggerMode(history, trigger, next, { skills, targetKind, gmailStatus }));
  const title = mode === "schedule" ? t("Zamanlama belirli saatlerde çalıştırır.") : mode === "event" ? t("Seçilen olay gerçekleştiğinde çalışır.") : t("Durum, koşul sağlandığında değerlendirilir.");
  const scheduleTrigger = trigger.type === "daily" || trigger.type === "weekly" || trigger.type === "interval" || trigger.type === "once" ? trigger : null;
  const scheduleWillUseMachine = Boolean(savedTrigger && automationScheduleChanged(trigger, savedTrigger));
  return <section className="grid gap-5" aria-label={t("Tetikleyici alanları")}>
    <AgentField label={t("Ne zaman çalışsın?")} mode="group"><ModeButtons value={mode} onChange={setMode} /></AgentField>
    <p className="m-0 text-[12px] text-[var(--customize-hint)]">{title}</p>
    {scheduleTrigger && <ScheduleFields history={history} savedTimezone={savedTimezone} scheduleWillUseMachine={scheduleWillUseMachine} trigger={scheduleTrigger} onChange={onChange} />}
    {trigger.type === "event" && <EventFields gmailStatus={gmailStatus} sourceUnavailable={sourceUnavailable} targetKind={targetKind} trigger={trigger} skills={skills} onChange={onChange} />}
    {trigger.type === "status" && <StatusFields gmailStatus={gmailStatus} sourceUnavailable={sourceUnavailable} targetKind={targetKind} trigger={trigger} skills={skills} onChange={onChange} />}
    {mode === "schedule" && <p className="m-0 flex items-center gap-1.5 text-[12px] text-muted-foreground"><CalendarClock aria-hidden="true" className="size-3.5" />{t("Amadeus sunucusunda çalışır; bilgisayarın açık kalması gerekmez.")}</p>}
  </section>;
}
