import { useState } from "react";
import { CustomizeListMessage, CustomizeSection } from "@/components/app/customize/customize-list";
import { Switch } from "@/components/ui/switch";
import { useMemoryReview } from "@/hooks/use-memory-review";
import { memoryReviewLayerName, memoryReviewStatusText, type MemoryReviewChange } from "@/lib/memory-review";
import { locale, t } from "@amadeus/chat-core/i18n";

const FIRST_ROWS = 10;
const ACTION_LABEL = { add: t("eklendi"), replace: t("değişti"), remove: t("silindi"), merge: t("birleştirildi"), move: t("uzun süreliye taşındı") } as const;

function changeText(change: MemoryReviewChange): string {
  if (change.action === "replace") return `${change.old_text ?? ""} → ${change.new_text ?? ""}`;
  if (change.action === "merge") return `${(change.old_text ?? "").split("\n").join(" + ")} → ${change.new_text ?? ""}`;
  return (change.action === "remove" || change.action === "move" ? change.old_text : change.new_text) ?? "";
}

function dateText(value: string): string {
  const date = new Date(value);
  return Number.isFinite(date.getTime()) ? date.toLocaleString(locale(), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" }) : "";
}

export function MemoryReviewSection() {
  const { state, saving, error, setEnabled, undo } = useMemoryReview();
  const [all, setAll] = useState(false);
  // No route (older gateway, feature off) means no section.
  if (state.kind === "missing") return null;
  if (state.kind === "loading") return null;
  if (state.kind === "error") {
    return <CustomizeSection count={0} title={t("Kendini geliştirme")}><CustomizeListMessage>{t("Kendini geliştirme ayarı alınamadı.")}</CustomizeListMessage></CustomizeSection>;
  }
  const { enabled, last, changes } = state.value;
  const status = memoryReviewStatusText(last);
  const shown = all ? changes : changes.slice(0, FIRST_ROWS);
  return (
    <CustomizeSection count={changes.length} title={t("Kendini geliştirme")}>
      <div className="flex min-h-[68px] items-center justify-between gap-5 border-b border-[var(--settings-row-divider)] py-2">
        <div className="min-w-0">
          <span className="block text-[13px] leading-[17px] font-medium text-foreground" id="memory-review-label">{t("Sohbetlerden öğren")}</span>
          <span className="block text-[12px] leading-4 text-text-dim">{t("Bir sohbette 10 mesajdan sonra kalıcı bilgileri belleğe kendisi yazar, bellek dolarken benzer kayıtları birleştirir, eskileri uzun süreli belleğe taşır. Sık istediğin işleri beceri olarak önerir. Claude, Codex ve yerel modellerde çalışır.")}</span>
        </div>
        <Switch aria-labelledby="memory-review-label" checked={enabled} disabled={saving} onCheckedChange={(next) => { void setEnabled(next); }} />
      </div>
      {status && <p className="py-2 text-[12px] leading-4 text-text-dim" role="status">{status}</p>}
      {error && <p className="py-2 text-[12px] leading-4 text-error" role="alert">{error}</p>}
      <h2 className="pt-3 pb-1 text-[13px] font-medium text-muted-foreground">{t("Son değişiklikler")}</h2>
      {changes.length === 0
        ? <CustomizeListMessage>{t("Henüz değişiklik yok.")}</CustomizeListMessage>
        : <ul>
          {shown.map((change) => (
            <li className="grid grid-cols-[minmax(0,1fr)_88px] items-center gap-5 border-b border-[var(--settings-row-divider)] py-2" key={change.id}>
              <div className="min-w-0">
                <span className="block break-words text-[13px] leading-[17px] text-foreground">
                  <span className="mr-2 text-[12px] font-medium text-muted-foreground">{change.status === "undone" ? t("geri alındı") : ACTION_LABEL[change.action]}</span>
                  {changeText(change)}
                </span>
                <span className="block text-[12px] leading-4 text-text-dim">{memoryReviewLayerName(change.scope, change.file)} · {dateText(change.at)}</span>
              </div>
              {change.status === "applied"
                ? <button className="h-8 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)] disabled:opacity-40" disabled={saving} onClick={() => { void undo(change.id); }} type="button">{t("Geri al")}</button>
                : <span />}
            </li>
          ))}
        </ul>}
      {changes.length > FIRST_ROWS && !all && <button className="py-3 text-[13px] leading-4 font-medium text-muted-foreground hover:text-foreground" onClick={() => setAll(true)} type="button">{t("Tümünü göster")}</button>}
    </CustomizeSection>
  );
}
