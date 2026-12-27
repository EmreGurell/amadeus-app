import { useEffect, useRef, type ReactNode } from "react";
import { Check, ChevronLeft, LoaderCircle } from "@/components/icons";
import { AgentAvatar } from "@/components/app/agent-avatar";
import { APPROVAL_MODES } from "@/components/app/customize/agent-approval-mode";
import type { AgentForm } from "@/components/app/customize/agent-dialog-types";
import { accessText, delegationText } from "@/components/app/customize/agent-editor-preview";
import type { AdminAgent } from "@/hooks/use-agents-admin";
import type { StoredAvatar } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

export type AgentEditorTab = "identity" | "work" | "permissions" | "skills" | "avatar" | "summary";

// The order a new bot is made in: one question a step, the last one shows everything before the bot is created.
export const CREATE_STEPS: { id: AgentEditorTab; label: string; title: string; hint: string }[] = [
  { id: "identity", label: t("Kimlik"), title: t("Bu bot kim?"), hint: t("Adını ve ne yapacağını yaz.") },
  { id: "avatar", label: t("Görünüm"), title: t("Nasıl görünsün?"), hint: t("İstersen geç; sonra da değiştirebilirsin.") },
  { id: "work", label: t("Model"), title: t("Hangi modelle çalışsın?"), hint: t("Emin değilsen olduğu gibi bırak.") },
  { id: "skills", label: t("Bağlantılar"), title: t("Neleri kullansın?"), hint: t("İşine yarayacak uygulama ve becerileri seç.") },
  { id: "permissions", label: t("İzinler"), title: t("Ne zaman sana sorsun?"), hint: t("En güvenlisi seçili gelir.") },
  { id: "summary", label: t("Özet"), title: t("Her şey yerinde mi?"), hint: t("Değiştirmek istediğin satıra bas.") },
];

export function createStepIndex(id: AgentEditorTab): number {
  return CREATE_STEPS.findIndex((step) => step.id === id);
}

export function CreateStepper({ active, reached, disabled, onSelect }: { active: AgentEditorTab; reached: number; disabled: boolean; onSelect: (id: AgentEditorTab) => void }) {
  const current = createStepIndex(active);
  return <nav aria-label={t("Bot oluşturma adımları")} className="@container">
    <ol className="flex items-center">
      {CREATE_STEPS.map((step, index) => {
        const done = index < reached && index !== current;
        return <li className={`flex items-center ${index > 0 ? "flex-auto" : ""}`} key={step.id}>
          {index > 0 && <span aria-hidden="true" className={`mx-1.5 h-px min-w-2 flex-1 ${index <= reached ? "bg-[var(--customize-accent)]" : "bg-[var(--customize-border)]"}`} />}
          <button aria-current={index === current ? "step" : undefined} className="flex shrink-0 items-center gap-2 rounded-lg p-1 text-[13px] outline-none focus-visible:ring-2 focus-visible:ring-ring" disabled={disabled} onClick={() => onSelect(step.id)} type="button">
            <span aria-hidden="true" className={`flex size-6 items-center justify-center rounded-full border text-[12px] font-semibold ${index === current
              ? "border-[var(--customize-primary)] bg-[var(--customize-primary)] text-[var(--customize-primary-ink)]"
              : done ? "border-[var(--customize-accent)] text-[var(--customize-accent)]" : "border-[var(--customize-border)] text-muted-foreground"}`}>{done ? <Check size={13} /> : index + 1}</span>
            <span className={index === current ? "font-semibold text-foreground" : "sr-only text-muted-foreground @2xl:not-sr-only"}>{step.label}</span>
          </button>
        </li>;
      })}
    </ol>
  </nav>;
}

export function CreateStepHeading({ active }: { active: AgentEditorTab }) {
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef(active);
  // The next step starts at its top, and a screen reader hears what it asks.
  useEffect(() => {
    if (shown.current === active) return;
    shown.current = active;
    heading.current?.closest("[data-editor-scroll]")?.scrollTo?.({ top: 0 });
    heading.current?.focus({ preventScroll: true });
  }, [active]);
  const step = CREATE_STEPS[createStepIndex(active)];
  return <div className="mt-8 mb-6">
    <h1 className="text-[20px] leading-7 font-semibold text-foreground outline-none" ref={heading} tabIndex={-1}>{step.title}</h1>
    <p className="mt-1 text-[13px] leading-5 text-muted-foreground">{step.hint}</p>
  </div>;
}

export function CreateStepFooter({ active, busy, onBack }: { active: AgentEditorTab; busy: boolean; onBack: () => void }) {
  const last = active === "summary";
  return <footer className="shrink-0 border-t border-[var(--customize-divider)] px-6 py-3 xl:px-[39px]">
    <div className="mx-auto flex max-w-[760px] items-center justify-between gap-3">
      {active === "identity" ? <span /> : <button className="inline-flex h-9 items-center gap-1 rounded-lg border border-[var(--customize-border)] pr-4 pl-2.5 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)] disabled:opacity-50" disabled={busy} onClick={onBack} type="button"><ChevronLeft aria-hidden="true" size={16} />{t("Geri")}</button>}
      <button className="inline-flex h-9 min-w-28 items-center justify-center gap-1.5 rounded-lg bg-[var(--customize-primary)] px-5 text-[13px] font-semibold text-[var(--customize-primary-ink)] hover:opacity-90 disabled:opacity-50" disabled={busy} form="agent-editor-form" type="submit">{busy && <LoaderCircle className="size-3.5 animate-spin" />}{last ? t("Botu oluştur") : t("Devam")}</button>
    </div>
  </footer>;
}

export function CreateSummary({ form, avatar, modelText, skillNames, delegationNames, onSelect }: {
  form: AgentForm;
  avatar: StoredAvatar | null;
  modelText: string;
  skillNames: string[];
  delegationNames: string[];
  onSelect: (id: AgentEditorTab) => void;
}) {
  const approval = APPROVAL_MODES.find((mode) => mode.id === form.approvalMode)?.label ?? form.approvalMode;
  const rows: { step: AgentEditorTab; label: string; value: ReactNode }[] = [
    { step: "identity", label: t("Ne yapsın?"), value: form.task.trim() },
    { step: "identity", label: t("Kişilik"), value: form.persona.trim() },
    { step: "work", label: t("Model"), value: modelText },
    { step: "skills", label: t("Bağlantılar ve beceriler"), value: skillNames.length > 0 ? skillNames.join(", ") : t("Seçilmedi") },
    { step: "permissions", label: t("Onay"), value: approval },
    { step: "permissions", label: t("Dosya erişimi"), value: accessText(form) },
    { step: "permissions", label: t("Başka bota iş verme"), value: delegationText(form, delegationNames) },
  ];
  return <div className="overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)]" data-create-summary="">
    <button className="flex w-full items-center gap-4 px-4 py-4 text-left outline-none hover:bg-[var(--settings-selected)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring" onClick={() => onSelect("avatar")} type="button">
      <AgentAvatar agent={{ id: form.id || "new-agent", name: form.name } as AdminAgent} animated avatarOverride={avatar} size={64} />
      <span className="min-w-0">
        <span className="block truncate text-[18px] leading-6 font-semibold text-foreground">{form.name}</span>
        <span className="mt-0.5 block truncate font-mono text-[12px] text-[var(--customize-hint)]">{form.id}</span>
      </span>
    </button>
    {rows.map((row) => <button className="grid w-full grid-cols-[160px_minmax(0,1fr)] gap-4 border-t border-[var(--customize-divider)] px-4 py-3 text-left text-[13px] leading-5 outline-none hover:bg-[var(--settings-selected)] focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring" key={row.label} onClick={() => onSelect(row.step)} type="button">
      <span className="text-muted-foreground">{row.label}</span>
      <span className="line-clamp-2 text-foreground">{row.value}</span>
    </button>)}
  </div>;
}
