import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { AgentField, AgentMore, agentControlClassName } from "@/components/app/customize/agent-dialog-ui";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { StoredAvatar } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const TEXTAREA = "resize-y rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 py-2.5 text-[13px] leading-5 text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0";

function FieldLabel({ label, hint }: { label: string; hint: string }) {
  return <span className="flex flex-wrap items-center gap-2"><span>{label}</span><span className="text-[12px] font-normal text-[var(--customize-hint)]">{hint}</span></span>;
}

export function AgentIdentityStep({ form, create, agent, avatar, avatarStorageAvailable, onChange, onChangeAvatar }: {
  form: AgentForm;
  create: boolean;
  agent?: AdminAgent;
  avatar: StoredAvatar | null;
  avatarStorageAvailable: boolean;
  onChange: (form: AgentForm) => void;
  onChangeAvatar: () => void;
}) {
  const avatarAgent = { id: form.id || "new-agent", name: form.name || t("Yeni Bot") } as AdminAgent;
  const nameField = <AgentField label={t("Ad")}>
    <Input autoFocus className={agentControlClassName()} onChange={(event) => onChange({ ...form, name: event.target.value })} required value={form.name} />
  </AgentField>;
  const idField = <AgentField label={<FieldLabel hint={t("sonradan değişmez")} label={t("ID")} />}>
    <Input className={`${agentControlClassName()} font-mono`} onChange={(event) => onChange({ ...form, id: event.target.value })} readOnly={!create} required={create} value={form.id} />
  </AgentField>;
  const enabled = <div className="flex items-center justify-between gap-4">
    <div><p className="text-[13px] font-medium text-foreground">{t("Etkin")}</p><p className="mt-1 text-[13px] text-muted-foreground">{t("Kapalı bot sohbet seçimcisinde görünmez, oda davetlerini reddeder.")}</p></div>
    <button aria-checked={!form.disabled} aria-label={t("Bot etkin")} className={`relative h-5 w-9 shrink-0 rounded-full transition-colors ${!form.disabled ? "bg-[var(--customize-accent)]" : "bg-[var(--customize-selected)]"}`} onClick={() => onChange({ ...form, disabled: !form.disabled })} role="switch" type="button"><span className={`absolute top-0.5 size-4 rounded-full bg-[var(--customize-primary-ink)] transition-transform ${!form.disabled ? "left-[18px]" : "left-0.5"}`} /></button>
  </div>;

  return <div className="grid gap-5">
    {/* A new bot has its own step for how it looks. */}
    {!create && <div className="flex items-center gap-4">
      <AgentAvatar agent={agent ?? avatarAgent} animated avatarOverride={avatar} size={56} />
      {avatarStorageAvailable && <button className="rounded-lg border border-[var(--customize-border)] px-3.5 py-2 text-[13px] font-medium text-foreground hover:bg-[var(--settings-selected)]" onClick={onChangeAvatar} type="button">{t("Avatarı değiştir")}</button>}
    </div>}
    {create ? nameField : <div className="grid gap-3 sm:grid-cols-2">{nameField}{idField}</div>}
    <AgentField label={t("Ne yapsın?")}>
      <Textarea className={`min-h-32 ${TEXTAREA}`} onChange={(event) => onChange({ ...form, task: event.target.value })} required value={form.task} />
    </AgentField>
    <AgentField label={<FieldLabel hint={t("kim olduğu, nasıl konuştuğu")} label={t("Kişilik")} />}>
      <Textarea className={`min-h-24 ${TEXTAREA}`} onChange={(event) => onChange({ ...form, persona: event.target.value })} required value={form.persona} />
    </AgentField>
    {create ? <AgentMore changed={form.disabled} title={t("ID ve etkinlik")}>{idField}{enabled}</AgentMore>
      : <div className="border-t border-[var(--customize-divider)] pt-5">{enabled}</div>}
  </div>;
}
