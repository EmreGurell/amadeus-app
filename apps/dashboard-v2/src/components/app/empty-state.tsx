import type { ComponentType, ReactNode } from "react";
import type { IconProps } from "@/components/icons";

/** A page or list with nothing in it yet: what it is for, and the way to start. */
export function EmptyState({ icon: Icon, title, children, action }: {
  icon: ComponentType<IconProps>;
  title: string;
  children: ReactNode;
  action?: ReactNode;
}) {
  return <div className="flex flex-col items-center rounded-xl border border-dashed border-[var(--customize-border)] px-6 py-10 text-center" data-empty-state="">
    <span aria-hidden="true" className="flex size-10 items-center justify-center rounded-xl bg-[var(--settings-selected)] text-foreground"><Icon size={20} /></span>
    <p className="mt-3 text-[15px] font-medium leading-5 text-foreground">{title}</p>
    <p className="mt-1.5 max-w-[440px] text-pretty text-[13px] leading-5 text-muted-foreground">{children}</p>
    {action && <div className="mt-4 flex flex-wrap items-center justify-center gap-2">{action}</div>}
  </div>;
}

const EMPTY_BUTTON = "inline-flex h-8 shrink-0 items-center whitespace-nowrap gap-1.5 rounded-lg px-3.5 text-[13px] font-semibold focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50";
export const EMPTY_PRIMARY = `${EMPTY_BUTTON} bg-primary text-primary-foreground hover:opacity-90`;
export const EMPTY_SECONDARY = `${EMPTY_BUTTON} border border-[var(--customize-border)] text-foreground hover:bg-[var(--settings-selected)]`;
