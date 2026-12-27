import { createContext, useCallback, useContext, useEffect, useId, useRef, useState, type ReactNode } from "react";
import { X } from "@/components/icons";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Spinner } from "@/components/ui/spinner";
import { t } from "@amadeus/chat-core/i18n";

export interface ConfirmDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  title: string;
  description: ReactNode;
  children?: ReactNode;
  error?: string | null;
  busy?: boolean;
  confirmLabel?: string;
  cancelLabel?: string;
  confirmDisabled?: boolean;
  destructive?: boolean;
  onConfirm: () => void;
  onCancel?: () => void;
}

export interface ConfirmOptions {
  title: string;
  description: ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  destructive?: boolean;
}

type ConfirmFunction = (options: ConfirmOptions) => Promise<boolean>;

interface ActiveConfirm extends ConfirmOptions {
  id: number;
}

interface PendingConfirm {
  id: number;
  resolve: (accepted: boolean) => void;
}

const ConfirmContext = createContext<ConfirmFunction | null>(null);

interface ConfirmDialogFooterProps {
  busy: boolean;
  confirmDisabled: boolean;
  destructive: boolean;
  confirmLabel: string;
  cancelLabel: string;
  onCancel?: () => void;
  onConfirm: () => void;
  onOpenChange: (open: boolean) => void;
}

function ConfirmDialogFooter({
  busy,
  confirmDisabled,
  destructive,
  confirmLabel,
  cancelLabel,
  onCancel,
  onConfirm,
  onOpenChange,
}: ConfirmDialogFooterProps) {
  const confirmButtonClassName = destructive
    ? "h-8 min-w-[72px] rounded-lg bg-[var(--error)] px-4 text-[12px] font-semibold text-[color:var(--tone-151516)] hover:bg-[var(--tone-ff7070)]"
    : "h-8 min-w-[72px] rounded-lg bg-[var(--tone-292a2e)] px-4 text-[12px] font-semibold text-foreground hover:bg-[var(--tone-34363a)]";

  return <DialogFooter className="-mx-0 -mb-0 flex-row gap-2 rounded-b-xl border-t border-[var(--customize-border)] bg-transparent px-6 py-4">
    <Button className="h-8 min-w-[80px] rounded-lg border border-[var(--customize-border)] bg-transparent px-4 text-[12px] hover:bg-[var(--surface)]" disabled={busy} onClick={() => { if (!busy) (onCancel ?? (() => onOpenChange(false)))(); }} variant="outline" type="button">
      {cancelLabel}
    </Button>
    <Button className={confirmButtonClassName} disabled={busy || confirmDisabled} onClick={onConfirm} type="button">
      {busy && <Spinner className="size-3.5" />}
      {confirmLabel}
    </Button>
  </DialogFooter>;
}

export function ConfirmDialog({
  open,
  onOpenChange,
  title,
  description,
  children,
  error,
  busy = false,
  confirmLabel = t("Sil"),
  cancelLabel = t("Vazgeç"),
  confirmDisabled = false,
  destructive = true,
  onConfirm,
  onCancel,
}: ConfirmDialogProps) {
  const descriptionId = useId();

  return (
    <Dialog open={open} onOpenChange={(next) => { if (!busy) onOpenChange(next); }}>
      <DialogContent aria-describedby={descriptionId} className="max-w-[440px] gap-0 overflow-hidden rounded-xl border border-[var(--customize-border)] bg-[var(--surface-raised)] p-0 shadow-[shadow:var(--shadow-dialog-md)] sm:max-w-[440px]" overlayClassName="bg-black/65" showCloseButton={false}>
        <DialogHeader className="relative gap-0 px-6 pt-5 pb-4">
          <DialogTitle className="text-[16px] leading-5 font-semibold text-foreground">{title}</DialogTitle>
          <DialogDescription className="mt-4 pr-5 text-[13px] leading-[19px] text-muted-foreground" id={descriptionId}>
            {description}
          </DialogDescription>
          {children}
          {error && <p className="mt-3 text-[12px] leading-[16px] text-error" role="alert">{error}</p>}
          <button aria-label={t("Kapat")} className="absolute top-4 right-4 flex size-6 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground" disabled={busy} onClick={() => { if (!busy) onOpenChange(false); }} type="button">
            <X aria-hidden="true" size={16} />
          </button>
        </DialogHeader>
        <ConfirmDialogFooter busy={busy} cancelLabel={cancelLabel} confirmDisabled={confirmDisabled} confirmLabel={confirmLabel}
          destructive={destructive} onCancel={onCancel} onConfirm={onConfirm} onOpenChange={onOpenChange} />
      </DialogContent>
    </Dialog>
  );
}

export function ConfirmProvider({ children }: { children: ReactNode }) {
  const [activeConfirm, setActiveConfirm] = useState<ActiveConfirm | null>(null);
  const pendingConfirm = useRef<PendingConfirm | null>(null);
  const nextConfirmId = useRef(0);

  const settleConfirm = useCallback((id: number, accepted: boolean) => {
    const pending = pendingConfirm.current;
    if (!pending || pending.id !== id) return;

    pendingConfirm.current = null;
    setActiveConfirm((current) => current?.id === id ? null : current);
    pending.resolve(accepted);
  }, []);

  const confirm = useCallback((options: ConfirmOptions) => new Promise<boolean>((resolve) => {
    pendingConfirm.current?.resolve(false);
    const id = ++nextConfirmId.current;
    pendingConfirm.current = { id, resolve };
    setActiveConfirm({ ...options, id });
  }), []);

  useEffect(() => () => {
    const pending = pendingConfirm.current;
    pendingConfirm.current = null;
    pending?.resolve(false);
  }, []);

  return (
    <ConfirmContext.Provider value={confirm}>
      {children}
      <ConfirmDialog
        open={activeConfirm !== null}
        title={activeConfirm?.title ?? ""}
        description={activeConfirm?.description ?? ""}
        confirmLabel={activeConfirm?.confirmLabel}
        cancelLabel={activeConfirm?.cancelLabel}
        destructive={activeConfirm?.destructive}
        onOpenChange={(open) => { if (!open && activeConfirm) settleConfirm(activeConfirm.id, false); }}
        onCancel={() => { if (activeConfirm) settleConfirm(activeConfirm.id, false); }}
        onConfirm={() => { if (activeConfirm) settleConfirm(activeConfirm.id, true); }}
      />
    </ConfirmContext.Provider>
  );
}

export function useConfirm(): ConfirmFunction {
  const confirm = useContext(ConfirmContext);
  if (!confirm) throw new Error("useConfirm must be used within a ConfirmProvider");
  return confirm;
}
