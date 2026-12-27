import { useState } from "react";
import { LoaderCircle } from "@/components/icons";
import { PluginUpdateDialog } from "@/components/app/customize/plugin-update-dialog";
import { errorMessage } from "@/components/app/customize/skill-dialog";
import { apiJson, type DashboardPlugin, type PluginUpdateCheck } from "@/lib/api";
import { t } from "@amadeus/chat-core/i18n";

// The backend may fetch the source again: clone limit plus margin.
const PLUGIN_TIMEOUT_MS = 90_000;

// "Güncellemeyi denetle": runs only when clicked; nothing is installed by it.
export function PluginUpdate({ plugin, onChanged }: { plugin: DashboardPlugin; onChanged: () => Promise<void> }) {
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<{ text: string; error: boolean } | null>(null);
  const [check, setCheck] = useState<PluginUpdateCheck | null>(null);

  async function run() {
    setBusy(true);
    setNote(null);
    try {
      const found = await apiJson<PluginUpdateCheck>("backend", "POST", `/plugins/${encodeURIComponent(plugin.id)}/check-update`, undefined, PLUGIN_TIMEOUT_MS);
      if (found.status === "degisti") setCheck(found);
      else setNote({ text: found.message ?? (found.status === "guncel" ? t("Güncel.") : ""), error: false });
    } catch (cause) {
      setNote({ text: errorMessage(cause), error: true });
    } finally {
      setBusy(false);
    }
  }

  return (
    <div className="mt-2 flex flex-wrap items-center gap-3 text-[12px]">
      <button
        aria-label={t("{pluginName}: Güncellemeyi denetle", { pluginName: plugin.name })}
        className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-lg border border-[var(--customize-border)] px-3 text-[12px] font-semibold hover:bg-[var(--surface)] disabled:opacity-40"
        disabled={busy}
        onClick={() => void run()}
        type="button"
      >
        {busy && <LoaderCircle aria-hidden="true" className="size-3 animate-spin" />}{t("Güncellemeyi denetle")}
      </button>
      {note && <span className={note.error ? "text-warning" : "text-muted-foreground"} role={note.error ? "alert" : "status"}>{note.text}</span>}
      <PluginUpdateDialog
        check={check}
        onClose={() => setCheck(null)}
        onUpdated={async () => { await onChanged(); }}
        plugin={plugin}
      />
    </div>
  );
}
