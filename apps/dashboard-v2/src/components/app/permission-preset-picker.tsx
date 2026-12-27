import { useEffect, useState } from "react";
import { Check, ChevronDown, Hand, ListChecks, ShieldCheck, Zap } from "@/components/icons";
import { PromptInputButton } from "@/components/ai-elements/prompt-input";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import type { ApprovalMode, PermissionPreset } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// The chat's permission preset (H5.1f): plan mode or one of the approval modes, in one picker. The labels are the
// client's own; the ids are fixed by the gateway, so its preset list (GET /v1/chat/permission-presets) is not read.
export const APPROVAL_MODE_OPTIONS: { id: ApprovalMode; label: string; description: string }[] = [
  { id: "ask", label: t("Her seferinde sor"), description: t("Yazma, komut ve klasör dışı erişimlerde sorar.") },
  { id: "auto_risky", label: t("Benim için onayla"), description: t("Sıradan işleri sormadan yapar, riskli olanları sorar.") },
  { id: "full_auto", label: t("Tam otomatik"), description: t("Engelli komutlar dışında her şeyi sormadan yapar. Konuşmaya çağrılan yardımcı botlara da geçer.") },
];
export const PLAN_PRESET_OPTION: { id: "plan"; label: string; description: string } = {
  id: "plan", label: t("Plan"), description: t("Dosyaları okur, değişiklik yapmadan plan çıkarır; planı onaylayınca devam eder."),
};

const presetIcons = { plan: ListChecks, ask: Hand, auto_risky: ShieldCheck, full_auto: Zap };

export function PermissionPresetPicker({ value, onChange, planAvailable = false, openPickerRequest = 0 }: {
  value: PermissionPreset; onChange: (preset: PermissionPreset) => void;
  // Plan is offered only where the chat has plan mode (chatPlanAvailable); a quick chat has none.
  planAvailable?: boolean; openPickerRequest?: number;
}) {
  const [open, setOpen] = useState(false);
  useEffect(() => { if (openPickerRequest > 0) setOpen(true); }, [openPickerRequest]);
  const options = planAvailable ? [PLAN_PRESET_OPTION, ...APPROVAL_MODE_OPTIONS] : APPROVAL_MODE_OPTIONS;
  const SelectedIcon = presetIcons[value];
  const selectedLabel = value === "plan" ? PLAN_PRESET_OPTION.label : APPROVAL_MODE_OPTIONS.find((option) => option.id === value)?.label;
  return <DropdownMenu open={open} onOpenChange={setOpen}>
    <DropdownMenuTrigger asChild>
      <PromptInputButton aria-label={t("İzin hazır ayarı: {selectedLabel}", { selectedLabel })}
        className={`min-w-0 shrink gap-2 text-xs ${value === "full_auto" ? "text-warning" : "text-muted-foreground"}`}>
        <SelectedIcon className="size-4 shrink-0" aria-hidden="true" data-testid={`approval-mode-icon-${value}`} />
        <span className="min-w-0 truncate">{selectedLabel}</span>
        <ChevronDown className="size-3 shrink-0 text-text-dim" aria-hidden="true" />
      </PromptInputButton>
    </DropdownMenuTrigger>
    <DropdownMenuContent align="start" side="top" sideOffset={8} collisionPadding={8}
      className="w-[280px] max-w-[calc(100vw-16px)] rounded-xl border border-picker-border bg-surface-raised p-1.5 text-foreground shadow-xl">
      {options.map((option) => {
        const Icon = presetIcons[option.id];
        const tone = option.id === "full_auto" ? "text-warning group-focus/dropdown-menu-item:!text-warning" : "text-foreground";
        // A radio item, as Radix builds its own (DropdownMenuRadioItem would add a second check of its own).
        return <DropdownMenuItem key={option.id} onSelect={() => onChange(option.id)}
          role="menuitemradio" aria-checked={value === option.id}
          className="gap-3 px-2 py-2.5 focus:bg-picker-selected">
          <Icon className={`size-4 ${tone}`} aria-hidden="true" data-testid={`approval-option-icon-${option.id}`} />
          <span className="grid min-w-0 flex-1 gap-1">
            <span className={`text-[13px] font-medium leading-4 ${tone}`}>{option.label}</span>
            <span className="line-clamp-3 text-xs leading-4 text-muted-foreground group-focus/dropdown-menu-item:!text-muted-foreground">{option.description}</span>
          </span>
          <span className="size-4 shrink-0">
            {value === option.id && <Check className="size-4 text-success" aria-hidden="true" data-testid="approval-mode-selected" />}
          </span>
        </DropdownMenuItem>;
      })}
    </DropdownMenuContent>
  </DropdownMenu>;
}
