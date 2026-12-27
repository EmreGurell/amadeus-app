import type { ButtonHTMLAttributes, ReactNode } from "react";
import { X } from "@/components/icons";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/components/ui/dialog";
import { t } from "@amadeus/chat-core/i18n";
export { memoryErrorMessage } from "@/components/app/customize/memory-error";

export function vaultRepoLabel(repoUrl: string): string {
  if (!repoUrl) return t("Yedek deposu seçilmemiş");
  try {
    const url = new URL(repoUrl);
    const parts = url.pathname.split("/").filter(Boolean);
    if (parts.length >= 2) return `${parts[0]}/${parts[1].replace(/\.git$/, "")}`;
  } catch {
    return repoUrl;
  }
  return repoUrl;
}

export function relativeAge(value: string): string {
  const timestamp = new Date(value).getTime();
  if (!Number.isFinite(timestamp)) return "";
  const minutes = Math.max(0, Math.floor((Date.now() - timestamp) / 60_000));
  if (minutes < 1) return t("şimdi");
  if (minutes < 60) return t("{minutes} dk önce", { minutes });
  const hours = Math.floor(minutes / 60);
  if (hours < 24) return t("{hours} sa önce", { hours });
  const days = Math.floor(hours / 24);
  return days < 30 ? t("{days} gün önce", { days }) : t("{days} ay önce", { days: Math.floor(days / 30) });
}

export function memoryFieldClassName(): string {
  return "h-9 rounded-lg border-[var(--customize-border)] bg-[var(--customize-input)] px-3 text-[13px] text-foreground placeholder:text-[var(--customize-hint)] focus-visible:border-ring focus-visible:ring-0";
}

export function MemoryPillButton({
  children,
  variant = "outline",
  className = "",
  type = "button",
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & { variant?: "outline" | "primary"; className?: string }) {
  const colors = variant === "primary"
    ? "bg-[var(--customize-primary)] text-[var(--customize-primary-ink)] hover:opacity-90"
    : "border border-[var(--customize-border)] text-foreground hover:bg-white/5";
  return <button className={`inline-flex h-8 min-w-20 items-center justify-center gap-1.5 rounded-lg px-4 text-[13px] font-semibold disabled:opacity-50 ${colors} ${className}`} type={type} {...props}>{children}</button>;
}

export function MemoryDialogFrame({
  open,
  onOpenChange,
  title,
  description,
  size,
  footer,
  children,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: string;
  size: "sync" | "vault" | "note";
  footer: ReactNode;
  children: ReactNode;
}) {
  const sizeClass = size === "note"
    ? "w-[min(480px,calc(100vw-32px))]"
    : size === "sync"
    ? "h-[min(604px,calc(100dvh-40px))] w-[min(600px,calc(100vw-32px))]"
    : "h-[min(680px,calc(100dvh-40px))] w-[min(960px,calc(100vw-32px))]";
  return (
    <>
      <style>{`body:has([data-memory-dialog]) [data-slot="dialog-overlay"]{background:var(--overlay-scrim)!important;backdrop-filter:none!important}`}</style>
      <Dialog onOpenChange={onOpenChange} open={open}>
        <DialogContent aria-label={title} className={`flex ${sizeClass} max-h-[calc(100dvh-40px)] max-w-none flex-col gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--customize-panel)] p-0 text-foreground shadow-2xl ring-0 outline-none`} data-memory-dialog="" showCloseButton={false}>
          <DialogTitle className="sr-only">{title}</DialogTitle>
          <DialogDescription className="sr-only">{description}</DialogDescription>
          <header className="flex shrink-0 items-start justify-between px-6 pt-5 pb-3">
            <div><h2 className="text-[16px] font-semibold leading-5 text-foreground">{title}</h2><p className="mt-1 text-[13px] leading-4 text-muted-foreground">{description}</p></div>
            <button aria-label={t("Dialog'u kapat")} className="flex size-7 items-center justify-center rounded-lg text-muted-foreground hover:bg-white/5 hover:text-foreground" onClick={() => onOpenChange(false)} type="button"><X aria-hidden="true" size={16} /></button>
          </header>
          {children}
          <footer className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-t border-[var(--customize-divider)] px-6 py-4">{footer}</footer>
        </DialogContent>
      </Dialog>
    </>
  );
}
