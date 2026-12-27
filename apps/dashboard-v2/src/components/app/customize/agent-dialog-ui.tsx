import { cloneElement, isValidElement, useEffect, useId, useRef, type ReactElement, type ReactNode } from "react";
import { ChevronRight } from "@/components/icons";
import { t } from "@amadeus/chat-core/i18n";

export interface CustomizeFieldProps {
  label: ReactNode;
  children: ReactNode | ((controlId: string) => ReactNode);
  mode?: "control" | "group";
  gapClassName?: string;
}

export function CustomizeField({ label, children, mode = "control", gapClassName = "gap-1.5" }: CustomizeFieldProps) {
  const controlId = useId();
  const className = `grid ${gapClassName} min-w-0 text-[13px] font-medium leading-4 text-[var(--customize-label)]`;

  if (mode === "group") {
    return (
      <fieldset className={`m-0 border-0 p-0 ${className}`}>
        {/* A legend is no grid item: the gap does not reach it. */}
        <legend className="mb-2 block">{label}</legend>
        {typeof children === "function" ? children(controlId) : children}
      </fieldset>
    );
  }

  const control = typeof children === "function"
    ? children(controlId)
    : isValidElement(children)
      ? cloneElement(children as ReactElement<{ id?: string }>, { id: controlId })
      : children;

  return (
    <div className={className}>
      <label htmlFor={controlId}><span>{label}</span></label>
      {control}
    </div>
  );
}

export function AgentField(props: CustomizeFieldProps) {
  return <CustomizeField {...props} />;
}

export function agentControlClassName(): string {
  return "h-9 w-full min-w-0 rounded-lg border border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-[1.5px] focus-visible:border-ring focus-visible:ring-0";
}

export function AgentNotice({ children, warning = false }: { children: ReactNode; warning?: boolean }) {
  return (
    <p className={`rounded-lg border px-3 py-2.5 text-[12px] leading-4 ${warning
      ? "border-warning/30 bg-warning/10 text-warning"
      : "border-[var(--customize-border)] bg-[var(--customize-input)] text-[var(--customize-hint)]"}`}>
      {children}
    </p>
  );
}

/** Settings most bots never need, behind one line that says whether any of them was changed. `open` opens it; it never closes it. */
export function AgentMore({ title, changed, open = false, children }: { title: string; changed: boolean; open?: boolean; children: ReactNode }) {
  const details = useRef<HTMLDetailsElement>(null);
  useEffect(() => { if (open && details.current) details.current.open = true; }, [open]);
  return <details className="group/more rounded-xl border border-[var(--customize-divider)]" data-agent-more="" ref={details}>
    <summary className="flex min-h-11 cursor-pointer list-none items-center gap-3 rounded-xl px-3.5 py-2.5 text-[13px] outline-none hover:bg-[var(--settings-selected)]/50 focus-visible:ring-2 focus-visible:ring-ring [&::-webkit-details-marker]:hidden">
      <span className="min-w-0 flex-1 font-medium text-foreground">{title}</span>
      <span className="shrink-0 text-muted-foreground">{changed ? t("Değiştirildi") : t("Varsayılan")}</span>
      <ChevronRight aria-hidden="true" className="shrink-0 text-muted-foreground transition-transform group-open/more:rotate-90" size={14} />
    </summary>
    <div className="grid gap-6 px-3.5 pt-3 pb-4">{children}</div>
  </details>;
}
