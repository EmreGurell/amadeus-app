import { useEffect, useRef, useState } from "react";
import { CustomizeSection } from "@/components/app/customize/customize-list";
import { SkillDialog } from "@/components/app/customize/skill-dialog";
import { answerSkillSuggestion, fetchMemoryReview, memoryReviewErrorText, type SkillSuggestion } from "@/lib/memory-review";
import { t } from "@amadeus/chat-core/i18n";

// Work the person keeps asking for, offered as a skill. Nothing is written
// until the person saves the form; no section when there is nothing to offer.
export function SkillSuggestions({ onSkillSaved }: { onSkillSaved: () => Promise<void> }) {
  const [rows, setRows] = useState<SkillSuggestion[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [picked, setPicked] = useState<SkillSuggestion | null>(null);
  const [open, setOpen] = useState(false);
  const mounted = useRef(true);

  useEffect(() => {
    mounted.current = true;
    // An older gateway, or one with the review off, has no route: no section.
    void fetchMemoryReview().then((view) => { if (mounted.current) setRows(view.suggestions ?? []); }).catch(() => {});
    return () => { mounted.current = false; };
  }, []);

  const answer = async (row: SkillSuggestion, word: "dismiss" | "done") => {
    setBusy(true);
    setError(null);
    try {
      const view = await answerSkillSuggestion(row.id, word);
      if (mounted.current) setRows(view.suggestions ?? []);
    } catch (failure) {
      if (mounted.current) setError(memoryReviewErrorText(failure, t("Kaydedilemedi, tekrar dene.")));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };
  const saved = async () => {
    await answer(picked!, "done");
    await onSkillSaved();
  };

  return (
    <>
      {rows.length > 0 && <CustomizeSection count={rows.length} title={t("Öneriler")}>
        {error && <p className="py-2 text-[12px] leading-4 text-error" role="alert">{error}</p>}
        <ul>
          {rows.map((row) => (
            <li className="flex items-center justify-between gap-5 border-b border-[var(--settings-row-divider)] py-2" key={row.id}>
              <div className="min-w-0">
                <span className="block break-words text-[13px] leading-[17px] font-medium text-foreground">{row.title}</span>
                <span className="block break-words text-[12px] leading-4 text-text-dim">{t("{times} kez istedin · {steps}", { times: row.times, steps: row.steps })}</span>
              </div>
              <div className="flex shrink-0 gap-2">
                <button className="h-8 rounded-lg px-3 text-[13px] font-medium text-muted-foreground hover:text-foreground disabled:opacity-40" disabled={busy} onClick={() => { void answer(row, "dismiss"); }} type="button">{t("İstemiyorum")}</button>
                <button className="h-8 rounded-lg border border-[var(--customize-border)] px-4 text-[13px] font-semibold text-foreground hover:bg-[var(--settings-selected)] disabled:opacity-40" disabled={busy} onClick={() => { setPicked(row); setOpen(true); }} type="button">{t("Beceri yap")}</button>
              </div>
            </li>
          ))}
        </ul>
      </CustomizeSection>}
      {picked && <SkillDialog initialDraft={`${picked.title}\n\n${picked.steps}`} onOpenChange={setOpen} onSaved={saved} open={open} />}
    </>
  );
}
