import { useState } from "react";
import { ListChecks, LoaderCircle } from "@/components/icons";
import { ConfirmDialog } from "@/components/app/confirm-dialog";
import { CustomizeListMessage, CustomizeSection } from "@/components/app/customize/customize-list";
import { LIST_ADDED_NOTE, PluginListAddDialog } from "@/components/app/customize/plugin-list-add-dialog";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import type { usePluginMarketplaces } from "@/hooks/use-plugin-marketplaces";
import type { PluginMarketplace } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const SMALL = "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold hover:bg-[var(--surface)] disabled:opacity-40";

function ListRow({ list, onReload, onRemove }: {
  list: PluginMarketplace;
  onReload: (list: PluginMarketplace) => Promise<void>;
  onRemove: (list: PluginMarketplace) => Promise<void>;
}) {
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function run(action: () => Promise<void>, done?: () => void) {
    setBusy(true);
    setError(null);
    try {
      await action();
      done?.();
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="border-b border-[var(--customize-divider)] py-3 last:border-b-0" data-list-row="">
      <div className="flex items-start gap-3">
        <ListChecks aria-hidden="true" className="mt-0.5 shrink-0 text-muted-foreground" size={20} strokeWidth={1.5} />
        <div className="min-w-0 flex-1 break-words">
          <div className="text-[13px] font-medium text-foreground">{list.name}</div>
          <div className="text-[12px] leading-4 text-muted-foreground">
            {t("{plugincount} eklenti{part} · {source}", { plugincount: list.plugin_count, part: list.commit ? ` · ${list.commit}` : "", source: list.source })}
          </div>
          <div className="text-[12px] leading-4 text-text-dim">{LIST_ADDED_NOTE}</div>
          {list.omitted > 0 && <div className="text-[12px] leading-4 text-warning">{t("{omitted} eklenti daha var, gösterilmedi.", { omitted: list.omitted })}</div>}
        </div>
      </div>
      <div className="mt-2 flex flex-wrap items-center gap-2 pl-8">
        <button aria-label={t("{listName}: Listeyi yenile", { listName: list.name })} className={SMALL} disabled={busy} onClick={() => void run(() => onReload(list))} type="button">
          {busy && <LoaderCircle aria-hidden="true" className="size-3 animate-spin" />}{t("Listeyi yenile")}
        </button>
        <button aria-label={t("{listName}: Kaldır", { listName: list.name })} className={SMALL} disabled={busy} onClick={() => setConfirming(true)} type="button">{t("Kaldır")}</button>
      </div>
      {error && <p className="mt-2 pl-8 text-[12px] text-warning" role="alert">{error}</p>}
      <ConfirmDialog
        busy={busy}
        confirmLabel={t("Listeyi kaldır")}
        description={t("“{listName}” listesi kaldırılsın mı? Bu listeden kurulan eklentiler kurulu kalır.", { listName: list.name })}
        error={error}
        onConfirm={() => void run(() => onRemove(list), () => setConfirming(false))}
        onOpenChange={setConfirming}
        open={confirming}
        title={t("Listeyi kaldır")}
      />
    </div>
  );
}

// "Listeler": the addresses the store reads from. Nothing here fetches on its own; adding and refreshing a list are the
// only clicks that reach the network.
export function PluginMarketplaces({ source }: { source: ReturnType<typeof usePluginMarketplaces> }) {
  const { lists, add, reload, remove, retry, syncError } = source;
  const [adding, setAdding] = useState(false);

  return (
    <div className="mt-10">
      <CustomizeSection
        action={<button className="inline-flex h-8 items-center rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold text-foreground hover:bg-[var(--surface)]" onClick={() => setAdding(true)} type="button">{t("Liste ekle…")}</button>}
        count={lists.length}
        title={t("Listeler")}
      >
        {syncError && (
          <p className="mb-2 flex flex-wrap items-center gap-2 text-[12px] text-warning" data-list-sync-error="" role="alert">
            {t("Değişiklik yapıldı ama listeler okunamadı; ekrandakiler eski olabilir.")}
            <button className={SMALL} onClick={() => void retry()} type="button">{t("Yeniden dene")}</button>
          </p>
        )}
        {lists.length === 0
          ? <CustomizeListMessage>{t("Henüz liste yok. Liste, başkalarının paylaştığı eklentileri bulduğun adrestir.")}</CustomizeListMessage>
          : lists.map((list) => <ListRow key={list.id} list={list} onReload={reload} onRemove={remove} />)}
      </CustomizeSection>
      <PluginListAddDialog onAdd={add} onOpenChange={setAdding} open={adding} />
    </div>
  );
}
