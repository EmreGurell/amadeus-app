import { useEffect, useRef, useState } from "react";
import { CustomizeListError, CustomizeListMessage, CustomizeSection, matchesCustomizeSearch, ShowMoreRows } from "@/components/app/customize/customize-list";
import { fetchLongMemory, forgetLongMemory, longMemoryOwner, type LongMemoryLine } from "@/lib/long-memory";
import { t } from "@amadeus/chat-core/i18n";

const FIRST_ROWS = 10;
const keyOf = (line: LongMemoryLine) => `${line.layer}\n${line.id}\n${line.text}`;

export function LongMemorySection({ query }: { query: string }) {
  const [lines, setLines] = useState<LongMemoryLine[] | "loading" | "missing" | "error">("loading");
  const [attempt, setAttempt] = useState(0);
  const [asking, setAsking] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState(false);
  const [all, setAll] = useState(false);
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    let live = true;
    fetchLongMemory().then((value) => { if (live) setLines(value); }).catch((failure: { status?: number }) => {
      if (live) setLines(failure.status === 404 ? "missing" : "error");
    });
    return () => { live = false; };
  }, [attempt]);

  if (lines === "loading" || lines === "missing") return null;
  if (lines === "error") {
    return <CustomizeSection count={0} title={t("Uzun süreli bellek")}>
      <CustomizeListError onRetry={() => setAttempt((n) => n + 1)}>{t("Uzun süreli bellek alınamadı.")}</CustomizeListError>
    </CustomizeSection>;
  }

  const forget = async (line: LongMemoryLine) => {
    setSaving(true);
    setError(false);
    try {
      const value = await forgetLongMemory(line);
      if (mounted.current) setLines(value);
    } catch (failure) {
      if (!mounted.current) return;
      // Someone else removed it: the list is what is out of date.
      if ((failure as { status?: number }).status === 404) setAttempt((n) => n + 1);
      else setError(true);
    } finally {
      if (mounted.current) { setSaving(false); setAsking(null); }
    }
  };

  const found = lines.filter((line) => matchesCustomizeSearch(query, line.text, longMemoryOwner(line)));
  const shown = all ? found : found.slice(0, FIRST_ROWS);
  return (
    <CustomizeSection count={lines.length} title={t("Uzun süreli bellek")}>
      <p className="border-b border-[var(--settings-row-divider)] pb-3 text-[12px] leading-4 text-text-dim">{t("Kısa belleğe sığmayan bilgiler burada durur. Bot, mesajınla ilgili olanları kendisi hatırlar.")}</p>
      {error && <p className="py-2 text-[12px] leading-4 text-error" role="alert">{t("Silinemedi, tekrar dene.")}</p>}
      {found.length === 0
        ? <CustomizeListMessage>{query ? t("Sonuç yok") : t("Henüz kayıt yok.")}</CustomizeListMessage>
        : <ul>
          {shown.map((line, index) => {
            const key = keyOf(line);
            return (
              <li className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-5 border-b border-[var(--settings-row-divider)] py-2" key={`${key}\n${index}`}>
                <div className="min-w-0">
                  <span className="block break-words text-[13px] leading-[17px] text-foreground">{line.text}</span>
                  <span className="block text-[12px] leading-4 text-text-dim">{longMemoryOwner(line)}</span>
                </div>
                {asking === key
                  ? <span className="flex gap-2">
                    <button className="h-8 rounded-lg border border-[var(--customize-border)] px-3 text-[13px] font-semibold text-error hover:bg-[var(--settings-selected)] disabled:opacity-40" disabled={saving} onClick={() => { void forget(line); }} type="button">{t("Evet, sil")}</button>
                    <button className="h-8 rounded-lg px-3 text-[13px] text-muted-foreground hover:text-foreground disabled:opacity-40" disabled={saving} onClick={() => setAsking(null)} type="button">{t("Vazgeç")}</button>
                  </span>
                  : <button className="h-8 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)] disabled:opacity-40" disabled={saving} onClick={() => setAsking(key)} type="button">{t("Sil")}</button>}
              </li>
            );
          })}
        </ul>}
      <ShowMoreRows expanded={all} onToggle={() => setAll(!all)} remaining={found.length - FIRST_ROWS} />
    </CustomizeSection>
  );
}
