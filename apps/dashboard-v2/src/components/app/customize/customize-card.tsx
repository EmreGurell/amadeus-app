import { useState, type ReactNode } from "react";
import { MoreHorizontal } from "@/components/icons";
import { LogoTile } from "@/components/app/customize/mcp-icon";
import { STORE_CARD } from "@/components/app/customize/store-tab";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Switch } from "@/components/ui/switch";
import { t } from "@amadeus/chat-core/i18n";

type StatusTone = "success" | "error" | "muted";

interface CustomizeCardProps {
  icon: ReactNode;
  /** A white tile for a brand's logo; without it a quiet one for a drawn icon. */
  logo?: boolean;
  title: string;
  subtitle: string;
  statusText?: string;
  statusTone?: StatusTone;
  checked?: boolean;
  toggleDisabled?: boolean;
  toggleLabel?: string;
  confirmToggleOff?: boolean;
  removeLabel?: string;
  onEdit?: () => void;
  warning?: string;
  /** Beside the menu when there is no status: where it came from. */
  note?: string;
  children?: ReactNode;
  onToggle?: (checked: boolean) => Promise<void>;
  onRemove?: () => Promise<void>;
}

const STATUS_DOT: Record<StatusTone, string> = { success: "bg-success", error: "bg-error", muted: "bg-text-dim" };

function errorMessage(error: unknown): string {
  return error instanceof Error && error.message ? error.message : t("İşlem başarısız oldu.");
}

/** Something that is here, drawn like a card of the store: its switch where the store has its button. */
export function CustomizeCard({
  icon, logo = false, title, subtitle, statusText, statusTone = "muted", checked, toggleDisabled = false,
  toggleLabel, confirmToggleOff = false, removeLabel = t("Sil"), onEdit, warning, note, onToggle, onRemove, children,
}: CustomizeCardProps) {
  const [confirmation, setConfirmation] = useState<"remove" | "toggle-off" | null>(null);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const hasToggle = typeof checked === "boolean" && onToggle !== undefined;

  async function runAction(action: () => Promise<void>) {
    setPending(true);
    setError(null);
    try {
      await action();
      setConfirmation(null);
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setPending(false);
    }
  }

  function requestToggle() {
    if (!hasToggle || toggleDisabled || pending) return;
    if (checked && confirmToggleOff) {
      setConfirmation("toggle-off");
      setError(null);
      return;
    }
    void runAction(() => onToggle(!checked));
  }

  return (
    <li className={STORE_CARD} data-installed-card="">
      {logo ? <LogoTile>{icon}</LogoTile>
        : <span aria-hidden="true" className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-[var(--customize-selected)] text-muted-foreground">{icon}</span>}
      <div className="flex min-w-0 flex-1 flex-col">
        <div className="flex min-h-7 items-center justify-between gap-3">
          <span className="min-w-0 truncate text-[14px] font-medium leading-5 text-foreground" title={title}>{title}</span>
          {hasToggle && <Switch
            aria-label={toggleLabel ?? t("{title} etkin", { title })}
            checked={checked}
            disabled={toggleDisabled || pending}
            onCheckedChange={requestToggle}
          />}
        </div>
        <p className="mt-1 line-clamp-2 text-[13px] leading-[18px] break-words text-muted-foreground" title={subtitle}>{subtitle}</p>
        {warning && <p className="mt-1 text-[12px] leading-4 text-warning">{warning}</p>}
        {error && confirmation === null && <p className="mt-1 text-[12px] leading-4 text-warning" role="status">{error}</p>}
        {children}
        <div className="mt-auto flex min-h-[30px] items-center justify-between gap-3 pt-1.5 text-[12px] leading-4 text-text-dim">
          {statusText ? <span className="inline-flex min-w-0 items-center gap-1.5"><span aria-hidden="true" className={`size-1.5 shrink-0 rounded-full ${STATUS_DOT[statusTone]}`} /><span className="truncate">{statusText}</span></span>
            : <span className="min-w-0 truncate" title={note}>{note}</span>}
          {(onEdit || onRemove) && <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button aria-label={t("{title} menüsü", { title })} className="-mr-1 flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground hover:bg-[var(--settings-selected)] hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring" type="button">
                <MoreHorizontal aria-hidden="true" size={16} strokeWidth={1.5} />
              </button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="w-28 min-w-28">
              {onEdit && <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={onEdit}>{t("Düzenle")}</DropdownMenuItem>}
              {onRemove && <DropdownMenuItem className="text-[13px]" disabled={pending} onSelect={() => setConfirmation("remove")} variant="destructive">
                {removeLabel}
              </DropdownMenuItem>}
            </DropdownMenuContent>
          </DropdownMenu>}
        </div>
      </div>
      <ConfirmDialog
        open={confirmation !== null}
        title={confirmation === "toggle-off" ? t("{title} bağlantısını kes", { title }) : t("Kaldır")}
        description={confirmation === "toggle-off"
          ? t("{title} bağlantısı kesilsin mi?", { title })
          : t("“{title}” kaldırılsın mı? Bu işlem geri alınamaz.", { title })}
        confirmLabel={confirmation === "toggle-off" ? t("Bağlantıyı kes") : removeLabel}
        cancelLabel={t("Vazgeç")}
        busy={pending}
        error={error}
        onOpenChange={(open) => {
          if (!open && !pending) {
            setConfirmation(null);
          }
        }}
        onCancel={() => {
          if (!pending) {
            setConfirmation(null);
          }
        }}
        onConfirm={() => {
          if (confirmation === "remove" && onRemove) void runAction(onRemove);
          if (confirmation === "toggle-off" && onToggle) void runAction(() => onToggle(false));
        }}
      />
    </li>
  );
}
