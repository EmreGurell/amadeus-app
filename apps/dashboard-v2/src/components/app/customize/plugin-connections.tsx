import { useCallback, useEffect, useState } from "react";
import { PluginConnectionDialog } from "@/components/app/customize/plugin-connection-dialog";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { apiJson, type DashboardPlugin, type PluginConnection } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

const STATUS_TEXT: Record<PluginConnection["status"], string> = {
  eklenmedi: t("eklenmedi"),
  eklendi: t("eklendi"),
  desteklenmiyor: t("desteklenmiyor"),
  yeniden_onay: t("yeniden onay gerekli"),
};

// The MCP servers a stored package declares. Adding one is a separate step.
export function PluginConnections({ plugin, onChanged }: { plugin: DashboardPlugin; onChanged: () => Promise<void> }) {
  const [items, setItems] = useState<PluginConnection[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [adding, setAdding] = useState<PluginConnection | null>(null);
  const [approving, setApproving] = useState<PluginConnection | null>(null);
  const added = plugin.connections?.added ?? 0;

  const load = useCallback(async () => {
    try {
      setItems(await apiJson<PluginConnection[]>("backend", "GET", `/plugins/${encodeURIComponent(plugin.id)}/connections`));
      setError(null);
    } catch (cause) {
      setError(errorMessage(cause));
    }
  }, [plugin.id]);

  // Read again when a connection is added or removed elsewhere.
  useEffect(() => { void load(); }, [load, added]);

  // Only offered when the new definition cannot be approved.
  async function removeConnection(item: PluginConnection) {
    try {
      await apiJson("backend", "DELETE", `/plugins/${encodeURIComponent(plugin.id)}/connections/${encodeURIComponent(item.server)}`);
      await load();
      await onChanged();
    } catch (cause) {
      setError(errorMessage(cause));
    }
  }

  if ((plugin.connections?.total ?? 0) === 0) return null;
  return (
    <section aria-label={t("{pluginName} bağlantıları", { pluginName: plugin.name })} className="mt-2.5 rounded-lg border border-[var(--customize-border)] px-3 py-2">
      <h3 className="mb-1 text-[13px] font-semibold text-foreground">{t("Bağlantılar")}</h3>
      {error && <p className="text-[12px] text-warning" role="alert">{error}</p>}
      <ul>
        {(items ?? []).map((item) => (
          <li className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 border-b border-[var(--customize-divider)] py-2 text-[12px] leading-4 last:border-b-0" key={item.server}>
            <div className="min-w-0 break-words">
              <span className="font-medium text-foreground">{item.server}</span>
              <span className="text-muted-foreground"> · {item.transport === "unknown" ? t("bilinmiyor") : item.transport} · </span>
              <span className={item.status === "eklendi" ? "text-success" : item.status === "desteklenmiyor" || item.status === "yeniden_onay" ? "text-warning" : "text-muted-foreground"}>
                {STATUS_TEXT[item.status]}{(item.status === "desteklenmiyor" || (item.status === "yeniden_onay" && item.supported === false)) && item.reason ? `: ${item.reason}` : ""}
              </span>
            </div>
            {item.status === "yeniden_onay" ? (
              item.supported === false ? (
                <button
                  className="h-7 shrink-0 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold hover:bg-[var(--surface)]"
                  onClick={() => void removeConnection(item)}
                  type="button"
                >{t("Bağlantıyı kaldır")}</button>
              ) : (
                <button
                  className="h-7 shrink-0 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold hover:bg-[var(--surface)] disabled:opacity-40"
                  disabled={!plugin.active}
                  onClick={() => setApproving(item)}
                  title={!plugin.active ? t("Eklenti devre dışı") : undefined}
                  type="button"
                >{t("Yeniden onayla…")}</button>
              )
            ) : (
              <button
                className="h-7 shrink-0 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold hover:bg-[var(--surface)] disabled:opacity-40"
                disabled={item.status !== "eklenmedi" || !plugin.active}
                onClick={() => setAdding(item)}
                title={!plugin.active ? t("Eklenti devre dışı") : undefined}
                type="button"
              >{t("Bağlantıyı ekle…")}</button>
            )}
          </li>
        ))}
      </ul>
      <PluginConnectionDialog
        connection={adding}
        onAdded={async () => { await load(); await onChanged(); }}
        onOpenChange={(open) => { if (!open) setAdding(null); }}
        plugin={plugin}
      />
      <PluginConnectionDialog
        connection={approving}
        onAdded={async () => { await load(); await onChanged(); }}
        onOpenChange={(open) => { if (!open) setApproving(null); }}
        plugin={plugin}
        reapprove
      />
    </section>
  );
}
