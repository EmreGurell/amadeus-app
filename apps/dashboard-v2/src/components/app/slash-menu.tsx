import type { ReactNode } from "react";
import { ChevronLeft, ChevronRight } from "@/components/icons";
import { t } from "@amadeus/chat-core/i18n";

export interface SlashMenuOption {
  id: string;
  label: string;
  description?: string;
  icon?: ReactNode;
  mono?: boolean;
  hasSubmenu?: boolean;
}

export interface SlashMenuGroup {
  label: string;
  items: SlashMenuOption[];
}

export const slashMenuOptionId = (index: number) => `slash-menu-option-${index}`;

export function SlashMenu({ groups, activeIndex, onActiveChange, onChoose, submenuTitle, onBack }: {
  groups: SlashMenuGroup[];
  activeIndex: number;
  onActiveChange: (index: number) => void;
  onChoose: (option: SlashMenuOption) => void;
  submenuTitle?: string;
  onBack?: () => void;
}) {
  let optionIndex = 0;
  const flatOptions = groups.flatMap((group) => group.items);
  return <div id="slash-menu-list" role="listbox" aria-label={submenuTitle ?? t("Slash menüsü")}
    className="absolute inset-x-0 bottom-full z-30 mb-2 max-h-[24rem] overflow-y-auto rounded-2xl border border-panel-border bg-surface-raised p-1.5 text-foreground shadow-xl">
    {submenuTitle && <div className="flex h-8 items-center gap-1 px-1.5 text-[12px] font-medium text-text-dim">
      <button type="button" aria-label={t("Üst menüye dön")} onMouseDown={(event) => event.preventDefault()}
        onClick={onBack} className="flex size-6 items-center justify-center rounded-md hover:bg-picker-selected hover:text-foreground">
        <ChevronLeft aria-hidden="true" className="size-3.5" />
      </button>
      <span>{submenuTitle}</span>
    </div>}
    {groups.map((group) => <div key={group.label} role="group" aria-label={group.label}>
      {group.items.length > 0 && <p className="px-1.5 pb-1 pt-2 text-[12px] leading-4 text-text-dim">{group.label}</p>}
      {group.items.map((option) => {
        const index = optionIndex++;
        const selected = activeIndex === index;
        return <button key={option.id} id={slashMenuOptionId(index)} type="button" role="option"
          aria-selected={selected} title={option.description} onMouseDown={(event) => event.preventDefault()}
          onMouseEnter={() => onActiveChange(index)} onClick={() => onChoose(option)}
          className={`flex min-h-9 w-full items-center gap-3 rounded-lg px-2 text-left transition-colors ${selected
            ? "bg-picker-selected text-foreground" : "text-foreground hover:bg-picker-selected"}`}>
          <span className="flex size-5 shrink-0 items-center justify-center text-muted-foreground">{option.icon}</span>
          <span className={`min-w-0 shrink-0 text-[13px] ${option.mono ? "font-mono" : "font-medium"}`}>{option.label}</span>
          {option.description && <span className="min-w-0 flex-1 truncate text-[12px] text-text-dim">{option.description}</span>}
          {option.hasSubmenu && <ChevronRight aria-hidden="true" className="ml-auto size-3.5 shrink-0 text-text-dim" />}
        </button>;
      })}
    </div>)}
    {flatOptions.length > 0 && <p className="px-2 pb-1 pt-2 text-[11px] text-text-dim">{t("↑↓ gezin · Enter/Tab seç · Esc kapat")}</p>}
  </div>;
}
