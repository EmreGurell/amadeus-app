import { Clock3, Cpu, FolderLock, Plug, Users, Zap } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { StoredAvatar } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const ACCESS_LABEL: Record<string, string> = {
  "": t("Otomatik"),
  none: t("Yok"),
  read_only: t("Salt okunur"),
  workspace_rw: t("Çalışma alanı"),
  full: t("Tam"),
};

export function accessText(form: AgentForm): string {
  return ACCESS_LABEL[form.filesystemAccess] ?? t("Otomatik");
}

export function delegationText(form: AgentForm, names: string[]): string {
  if (!form.delegationEnabled) return t("Kapalı");
  return names.length === 0 ? t("Açık · tüm botlar") : t("Açık · {delegationNames}", { delegationNames: names.join(", ") });
}

interface AgentEditorPreviewProps {
  agent?: AdminAgent;
  form: AgentForm;
  brandLabel: string;
  modelLabel: string;
  selectedSkillCount: number;
  delegationNames: string[];
  avatar: StoredAvatar | null;
}

function PreviewRow({ icon, label, value }: { icon: React.ReactNode; label: string; value: string }) {
  return <div className="grid grid-cols-[16px_minmax(0,1fr)_minmax(0,1.35fr)] items-center gap-2.5 text-[13px]">
    <span className="text-muted-foreground" aria-hidden="true">{icon}</span>
    <span className="text-muted-foreground">{label}</span>
    <span className="truncate text-right font-medium text-foreground">{value}</span>
  </div>;
}

export function AgentEditorPreview({ agent, form, brandLabel, modelLabel, selectedSkillCount, delegationNames, avatar }: AgentEditorPreviewProps) {
  const previewAgent = { ...agent, id: form.id || agent?.id || "new-agent", name: form.name || t("Yeni Bot") } as AdminAgent;
  const timeout = form.timeoutSeconds.trim() || "600";
  const maxTurns = form.maxTurns.trim() || "40";

  return <aside aria-label={t("Bot önizlemesi")} className="h-fit w-full rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-6 xl:sticky xl:top-4 xl:w-[400px]">
    <div className="text-[12px] font-semibold tracking-[0.12em] text-[var(--customize-hint)]">{t("ÖNİZLEME")}</div>
    <div className="mt-4 flex items-center gap-4">
      <AgentAvatar agent={previewAgent} animated avatarOverride={avatar} size={72} />
      <div className="min-w-0">
        <h2 className="truncate text-[18px] font-semibold leading-6 text-foreground">{form.name || t("Yeni Bot")}</h2>
        <p className="mt-0.5 truncate font-mono text-[13px] text-[var(--customize-hint)]">{form.id || "bot-id"}</p>
      </div>
    </div>
    <p className="mt-5 line-clamp-2 min-h-10 text-[13px] leading-5 text-muted-foreground">{form.persona.trim() || t("Botun kısa persona açıklaması burada görünür.")}</p>
    <div className="my-5 h-px bg-[var(--customize-divider)]" />
    <div className="grid gap-4">
      <PreviewRow icon={<Cpu size={16} strokeWidth={1.6} />} label={t("Model")} value={`${brandLabel} · ${modelLabel}`} />
      <PreviewRow icon={<Zap size={16} strokeWidth={1.6} />} label={t("Beceriler")} value={t("{selectedSkillCount} seçili", { selectedSkillCount })} />
      <PreviewRow icon={<FolderLock size={16} strokeWidth={1.6} />} label={t("Dosya erişimi")} value={accessText(form)} />
      <PreviewRow icon={<Users size={16} strokeWidth={1.6} />} label={t("Başka bota iş verme")} value={delegationText(form, delegationNames)} />
      <PreviewRow icon={<Clock3 size={16} strokeWidth={1.6} />} label={t("Zaman aşımı")} value={t("{timeout} sn · {maxTurns} tur", { timeout, maxTurns })} />
    </div>
    <div className="my-5 h-px bg-[var(--customize-divider)]" />
    <p className="text-[12px] text-[var(--customize-hint)]">{t("Sohbette")}</p>
    <div className="mt-3 inline-flex h-[34px] max-w-full items-center gap-2 rounded-full border border-[var(--customize-border)] bg-[var(--customize-input)] px-2">
      <AgentAvatar agent={previewAgent} avatarOverride={avatar} size={20} />
      <span className="max-w-28 truncate text-[13px] font-semibold text-foreground">{form.name || t("Yeni Bot")}</span>
      <span className="max-w-32 truncate text-[13px] text-muted-foreground">{modelLabel}</span>
      <Plug aria-hidden="true" className="size-3.5 shrink-0 text-[var(--customize-hint)]" />
    </div>
  </aside>;
}
