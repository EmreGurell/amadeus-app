import type { SubagentQueryStatus } from "@/hooks/use-subagents";
import { locale, t } from "@amadeus/chat-core/i18n";

export function SubagentQueryNotice({ status, onRefresh }: {
  status?: SubagentQueryStatus;
  onRefresh: () => void;
}) {
  if (!status) return null;
  if (status.error) return <div role="alert" className="mb-3 text-[12px] text-warning">
    <p>{status.lastSuccessAt === null ? t("Yardımcı botlar yüklenemedi.") : t("Güncellenemedi; son bilgiler gösteriliyor.")}</p>
    {status.lastSuccessAt !== null && <p className="mt-1 text-[12px] text-muted-foreground">
      {t("Son güncelleme: {value}", { value: new Date(status.lastSuccessAt).toLocaleTimeString(locale()) })}
    </p>}
    <button type="button" aria-label={t("Yardımcı botları yeniden yükle")} onClick={onRefresh}
      disabled={status.loading} className="mt-1 underline underline-offset-2 disabled:opacity-50">
      {status.loading ? t("Yeniden deneniyor…") : t("Yeniden dene")}
    </button>
  </div>;
  // Only for the first answer: a line that came and went with every poll moved everything under it.
  return status.loading && status.lastSuccessAt === null
    ? <p role="status" className="mb-3 text-[12px] text-muted-foreground">{t("Yardımcı botlar yükleniyor…")}</p> : null;
}
