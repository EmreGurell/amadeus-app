import { AgentField } from "@/components/app/customize/agent-dialog-ui";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { t } from "@amadeus/chat-core/i18n";

export function AgentWorkspaceStep({ form, onChange }: {
  form: AgentForm;
  onChange: (form: AgentForm) => void;
}) {
  const accessOptions = [
    { id: "", label: t("Otomatik"), detail: t("Çalışma klasöründe okur ve yazar; dışına çıkması gerekince sana sorar.") },
    { id: "read_only", label: t("Salt okunur"), detail: t("Hiçbir yere yazmaz; klasör dışı okuma için sorar.") },
    { id: "none", label: t("Yok"), detail: t("Dosya araçları kapalı") },
    ...(form.filesystemAccess === "workspace_rw" || form.filesystemAccess === "full"
      ? [{ id: form.filesystemAccess, label: t("{part} (eski ayar)", { part: form.filesystemAccess === "full" ? t("Tam") : t("Çalışma alanı") }), detail: t("Kayıtlı dosya erişimi ayarı") }] : []),
  ];
  return <div className="grid gap-4">
    <AgentField label={t("Dosya erişimi")} mode="group">
      <div className="grid gap-2">
        {accessOptions.map((option) => <button aria-pressed={form.filesystemAccess === option.id} className={`grid min-h-10 grid-cols-[16px_128px_minmax(0,1fr)] items-center gap-3 rounded-lg border px-3 text-left transition-colors ${form.filesystemAccess === option.id ? "border-[1.5px] border-[var(--customize-accent)] bg-[var(--customize-panel)]" : "border-[var(--customize-divider)] hover:bg-white/[0.025]"}`} key={option.id || "automatic"} onClick={() => onChange({ ...form, filesystemAccess: option.id })} type="button">
          <span className={`flex size-3.5 items-center justify-center rounded-full border ${form.filesystemAccess === option.id ? "border-[var(--customize-accent)]" : "border-[var(--customize-unselected)]"}`}>{form.filesystemAccess === option.id && <span className="size-1.5 rounded-full bg-[var(--customize-accent)]" />}</span>
          <span className="text-[13px] font-medium text-foreground">{option.label}</span>
          <span className="text-[13px] text-muted-foreground">{option.detail}</span>
        </button>)}
      </div>
    </AgentField>
  </div>;
}
