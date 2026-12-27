import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { useShortcutOverrides } from "@/hooks/use-shortcuts";
import { SHORTCUT_DEFINITIONS, effectiveBinding, formatBinding } from "@/lib/shortcuts";
import { t } from "@amadeus/chat-core/i18n";

const GROUPS = [t("Gezinme"), t("Sohbet"), t("Görünüm")] as const;

// Read-only cheat sheet of the in-app shortcuts as the reader currently has them bound.
export function ShortcutHelpDialog({ open, onOpenChange, onEdit }: {
  open: boolean; onOpenChange: (open: boolean) => void; onEdit: () => void;
}) {
  const overrides = useShortcutOverrides();
  return <Dialog onOpenChange={onOpenChange} open={open}>
    <DialogContent aria-describedby="shortcut-help-description" className="max-w-[460px] gap-0 p-0">
      <DialogHeader className="px-5 pt-5 pb-3">
        <DialogTitle className="text-[15px]">{t("Kısayollar")}</DialogTitle>
        <DialogDescription className="text-[12px] leading-4" id="shortcut-help-description">{t("Uygulama içi kısayollar.")}</DialogDescription>
      </DialogHeader>
      <div className="max-h-[60vh] overflow-y-auto px-5 pb-2">
        {GROUPS.map((group) => <section aria-label={group} className="mb-3" key={group}>
          <h2 className="pb-1 text-[12px] font-medium text-text-dim">{group}</h2>
          <ul>
            {SHORTCUT_DEFINITIONS.filter((definition) => definition.group === group).map((definition) => {
              const binding = effectiveBinding(definition.id, overrides);
              return <li className="flex min-h-8 items-center justify-between gap-4 text-[13px]" key={definition.id}>
                <span className="text-foreground">{definition.label}</span>
                {binding === null ? <span className="text-[12px] text-text-dim">{t("Kapalı")}</span>
                  : <kbd className="font-sans text-[12px] text-muted-foreground" data-shortcut-keys="">{formatBinding(binding)}</kbd>}
              </li>;
            })}
          </ul>
        </section>)}
      </div>
      <div className="flex justify-end px-5 pb-4">
        <Button className="text-[12px]" onClick={onEdit} type="button" variant="outline">{t("Kısayolları düzenle")}</Button>
      </div>
    </DialogContent>
  </Dialog>;
}
