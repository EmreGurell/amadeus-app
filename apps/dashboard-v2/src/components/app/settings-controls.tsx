import { useId, type ReactNode } from "react";
import { ChevronRight } from "@/components/icons";
import { t } from "@amadeus/chat-core/i18n";

// The one look of every settings page: a page title, sections, and rows in a rounded card.
export const SETTINGS_INPUT = "h-8 w-full min-w-0 rounded-lg border border-settings-frame bg-settings-background px-2.5 text-[13px] text-foreground outline-none placeholder:text-text-dim focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50";
export const SETTINGS_BUTTON = "inline-flex h-8 shrink-0 items-center justify-center gap-1.5 rounded-lg bg-settings-selected px-3.5 text-[13px] font-medium text-foreground outline-none hover:bg-settings-frame focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-default disabled:opacity-40";

export function SettingsPage({ title, description, children }: { title: string; description?: ReactNode; children: ReactNode }) {
  return <div className="mx-auto w-full max-w-[720px] px-8 pt-10 pb-12">
    <h1 className="text-[20px] font-semibold leading-7 text-foreground">{title}</h1>
    {description && <p className="mt-1 text-[13px] leading-5 text-muted-foreground">{description}</p>}
    {children}
  </div>;
}

export function SettingsCard({ children, className = "" }: { children: ReactNode; className?: string }) {
  return <div className={`divide-y divide-settings-row-divider overflow-hidden rounded-xl border border-settings-row-divider bg-settings-strip empty:hidden ${className}`}>{children}</div>;
}

/** `bare` leaves the content outside a card. */
export function SettingsSection({ title, description, headingId, action, bare = false, children }: {
  title: string; description?: ReactNode; headingId?: string; action?: ReactNode; bare?: boolean; children: ReactNode;
}) {
  const ownId = useId();
  const id = headingId ?? ownId;
  return <section aria-labelledby={id} className="mt-8" data-settings-section={title}>
    <div className="mb-2.5 flex items-end justify-between gap-4">
      <div className="min-w-0">
        <h2 className="text-[14px] font-semibold leading-5 text-foreground" id={id}>{title}</h2>
        {description && <p className="mt-0.5 text-[13px] leading-5 text-muted-foreground">{description}</p>}
      </div>
      {action}
    </div>
    {bare ? children : <SettingsCard>{children}</SettingsCard>}
  </section>;
}

/** One line in a SettingsCard: what it is and how it stands now; opened, the settings themselves. One is open at a time. `open` starts it open (an error). */
export function SettingsFold({ title, description, summary, warn = false, open = false, children }: {
  title: string; description?: ReactNode; summary?: ReactNode; warn?: boolean; open?: boolean; children: ReactNode;
}) {
  return <details className="group/fold" data-settings-section={title} name="settings-fold" open={open || undefined}>
    <summary className="flex min-h-[56px] cursor-pointer list-none items-center gap-4 px-4 py-3 outline-none hover:bg-settings-selected/40 focus-visible:ring-1 focus-visible:ring-inset focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
      <h2 className="shrink-0 text-[14px] leading-5 text-foreground">{title}</h2>
      <span className={`min-w-0 flex-1 truncate text-right text-[13px] ${warn ? "text-warning" : "text-muted-foreground"}`} data-fold-summary="">{summary}</span>
      <ChevronRight aria-hidden="true" className="shrink-0 text-muted-foreground transition-transform group-open/fold:rotate-90" size={14} />
    </summary>
    <div className="px-4 pt-1 pb-4">
      {description && <p className="mb-3 text-[13px] leading-[18px] text-muted-foreground">{description}</p>}
      {children}
    </div>
  </details>;
}

/** `stacked` gives the control a fixed column, for a select with notes beneath it. */
export function SettingRow({ title, description, stacked = false, children }: { title: ReactNode; description?: ReactNode; stacked?: boolean; children?: ReactNode }) {
  return (
    <div className={`flex min-h-[56px] justify-between gap-6 px-4 py-3 ${stacked ? "items-start" : "items-center"}`}>
      <div className="min-w-0 flex-1">
        <div className="text-[14px] leading-5 text-foreground">{title}</div>
        {description && <p className="mt-0.5 text-[13px] leading-[18px] text-muted-foreground">{description}</p>}
      </div>
      {children != null && <div className={stacked ? "w-[240px] shrink-0" : "flex shrink-0 items-center gap-2"}>{children}</div>}
    </div>
  );
}

export function SettingNote({ children }: { children: ReactNode }) {
  return <p className="px-4 py-3 text-[13px] leading-[18px] text-muted-foreground">{children}</p>;
}

export function SettingSelect({ label, value, onChange, disabled, className = "w-[220px]", children }: {
  label: string;
  value: string;
  onChange: (value: string) => void;
  disabled?: boolean;
  className?: string;
  children: ReactNode;
}) {
  return (
    <select
      aria-label={label}
      className={`h-8 shrink-0 rounded-lg border border-settings-frame bg-settings-background px-2.5 text-[13px] text-foreground outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:cursor-not-allowed disabled:opacity-50 ${className}`}
      disabled={disabled}
      onChange={(event) => onChange(event.target.value)}
      value={value}
    >{children}</select>
  );
}

export function SettingSegments<T extends string>({ label, value, options, onChange }: {
  label: string; value: T; options: readonly { value: T; label: string }[]; onChange: (value: T) => void;
}) {
  return <div aria-label={label} className="flex shrink-0 rounded-lg border border-settings-frame bg-settings-background p-0.5" role="radiogroup">
    {options.map((option) => (
      <button aria-checked={value === option.value} key={option.value} onClick={() => onChange(option.value)} role="radio" type="button"
        className="h-[26px] rounded-md px-3 text-[13px] text-muted-foreground outline-none hover:text-foreground focus-visible:ring-1 focus-visible:ring-ring aria-checked:bg-settings-frame aria-checked:text-foreground">
        {option.label}
      </button>
    ))}
  </div>;
}

export function ThingsToKnow({ lines }: { lines: readonly string[] }) {
  return <details className="mt-3" data-things-to-know="">
    <summary className="cursor-pointer text-[13px] text-muted-foreground hover:text-foreground">{t("Bilmen gerekenler")}</summary>
    <ul className="mt-2 list-disc space-y-1 pl-5 text-[13px] leading-[18px] text-muted-foreground">
      {lines.map((line) => <li key={line}>{line}</li>)}
    </ul>
  </details>;
}
