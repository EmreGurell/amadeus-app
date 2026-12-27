import { useEffect, useId, useRef, useState, type FormEvent, type KeyboardEvent } from "react";
import { ChevronDown, Pause, Play, Plus, Target, Trash2, X } from "@/components/icons";
import type { ChatGoalControls } from "@/hooks/use-chat-goal";
import { formatGoalTokens, goalActions, goalBadge, goalBudgetText, goalProgress, type ChatGoal, type ChatGoalBudget,
  type GoalBadgeTone } from "@/lib/chat-goal";
import { t } from "@amadeus/chat-core/i18n";

// The chat's goal (H7.1c): a thin strip above the composer, with the other strips of the composer dock (queue,
// sub-agent approvals). The objective on one line opens to the whole goal; the status is said in words, the budget in
// turns and tokens; the buttons are what the gateway lets the person do in that status.

const TONE: Record<GoalBadgeTone, { text: string; dot: string }> = {
  running: { text: "text-foreground", dot: "bg-success motion-safe:animate-pulse" },
  waiting: { text: "text-muted-foreground", dot: "bg-muted-foreground" },
  warning: { text: "text-warning", dot: "bg-warning" },
  error: { text: "text-error", dot: "bg-error" },
  done: { text: "text-success", dot: "bg-success" },
};
// The statuses whose note says why the goal is not going on.
const NOTE_UNDER_STATUS = new Set(["paused", "blocked", "budget_limited", "usage_limited"]);

const actionButton = "inline-flex h-6 shrink-0 items-center gap-1 rounded-[3px] px-1.5 text-[12px] text-muted-foreground "
  + "transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring "
  + "disabled:pointer-events-none disabled:opacity-50";
const inputClass = "h-7 w-24 rounded-[3px] border border-panel-border bg-transparent px-2 font-mono text-[12px] tabular-nums "
  + "text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring";

function elapsedText(seconds: number): string {
  if (seconds < 60) return t("{seconds} sn", { seconds: Math.round(seconds) });
  const minutes = Math.floor(seconds / 60);
  if (minutes < 60) return t("{minutes} dk", { minutes });
  const hours = Math.floor(minutes / 60);
  return minutes % 60 ? t("{hours} sa {minutes} dk", { hours, minutes: minutes % 60 }) : t("{hours} sa", { hours });
}

export function GoalCard({ goal: controls }: { goal: ChatGoalControls }) {
  const { goal, visible } = controls;
  if (!visible || !goal) return null;
  // A new goal starts closed, with no open form.
  return <GoalStrip key={goal.id} goal={goal} controls={controls} />;
}

function GoalStrip({ goal, controls }: { goal: ChatGoal; controls: ChatGoalControls }) {
  const [open, setOpen] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [raising, setRaising] = useState(false);
  const detailsId = useId();
  const badge = goalBadge(goal, controls.continuing);
  const tone = TONE[badge.tone];
  const actions = goalActions(goal);
  const budget = goalBudgetText(goal);
  const progress = Math.round(goalProgress(goal) * 100);
  const note = goal.lastNote.trim();
  const noteUnder = note !== "" && NOTE_UNDER_STATUS.has(goal.status);
  const busy = controls.busy;

  // Escape closes what is open: the confirmation, the form, then the details.
  const onKeyDown = (event: KeyboardEvent<HTMLElement>) => {
    if (event.key !== "Escape") return;
    if (confirming) setConfirming(false);
    else if (raising) setRaising(false);
    else if (open) setOpen(false);
    else return;
    event.stopPropagation();
  };

  return <section aria-label={t("Hedef")} data-goal-card="" onKeyDown={onKeyDown}
    className="mb-2 min-w-0 rounded-[3px] border border-panel-border bg-surface-raised px-2 py-1 text-[12px]">
    <div className="flex min-w-0 items-center gap-2">
      <button type="button" aria-label={t("Hedef ayrıntıları")} aria-expanded={open} aria-controls={open ? detailsId : undefined}
        onClick={() => setOpen((value) => !value)}
        className="flex min-w-0 flex-1 items-center gap-1.5 rounded-sm text-left text-foreground focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring">
        <Target aria-hidden="true" size={13} className="shrink-0 text-muted-foreground" />
        <span className="min-w-0 truncate" title={goal.objective}>{goal.objective}</span>
        <ChevronDown aria-hidden="true" size={12} className={`shrink-0 text-text-dim transition-transform ${open ? "rotate-180" : ""}`} />
      </button>
      <span className={`inline-flex shrink-0 items-center gap-1 font-mono text-[12px] uppercase tracking-wide ${tone.text}`}>
        <span aria-hidden="true" className={`size-1.5 rounded-full ${tone.dot}`} />
        <span data-goal-status={goal.status}>{badge.label}</span>
      </span>
      <span className="hidden shrink-0 font-mono text-[12px] tabular-nums text-text-dim sm:inline">
        {budget.turns} · {budget.tokens}
      </span>
      <div data-goal-actions="" className="flex shrink-0 items-center gap-0.5">
        {actions.pause && <button type="button" aria-label={t("Hedefi duraklat")} disabled={busy} className={actionButton}
          onClick={() => { void controls.pause(); }}><Pause aria-hidden="true" size={12} />{t("Duraklat")}</button>}
        {actions.resume && <button type="button" aria-label={t("Hedefi sürdür")} disabled={busy} className={actionButton}
          onClick={() => { void controls.resume(); }}><Play aria-hidden="true" size={12} />{t("Sürdür")}</button>}
        {actions.raise && <button type="button" aria-label={t("Hedef bütçesini artır")} aria-expanded={raising} disabled={busy}
          className={actionButton} onClick={() => { setConfirming(false); setRaising((value) => !value); }}>
          <Plus aria-hidden="true" size={12} />{t("Bütçe")}</button>}
        {actions.clear && <button type="button" aria-label={t("Hedefi temizle")} disabled={busy} className={actionButton}
          onClick={() => { setRaising(false); setConfirming(true); }}><Trash2 aria-hidden="true" size={12} />{t("Temizle")}</button>}
        {actions.dismiss && <button type="button" aria-label={t("Hedef kartını kapat")} disabled={busy} className={actionButton}
          onClick={controls.dismiss}><X aria-hidden="true" size={12} />{t("Kapat")}</button>}
      </div>
    </div>
    <div role="progressbar" aria-label={t("Hedef bütçesi")} aria-valuemin={0} aria-valuemax={100} aria-valuenow={progress}
      aria-valuetext={`${budget.turns}, ${budget.tokens}`} className="mt-1 h-0.5 w-full overflow-hidden rounded-full bg-panel-border">
      <div className={`h-full ${progress >= 100 ? "bg-warning" : "bg-muted-foreground"}`} style={{ width: `${progress}%` }} />
    </div>
    <p className="mt-1 font-mono text-[12px] tabular-nums text-text-dim sm:hidden">{budget.turns} · {budget.tokens}</p>
    {noteUnder && <p data-goal-note="" className="mt-1 break-words text-[12px] text-text-dim wrap-anywhere">{note}</p>}
    {controls.error && <p role="alert" className="mt-1 text-[12px] text-warning">{controls.error}</p>}
    {confirming && <ClearConfirm busy={busy} onCancel={() => setConfirming(false)}
      onClear={() => { setConfirming(false); void controls.clear(); }} />}
    {raising && <BudgetForm goal={goal} controls={controls} onDone={() => setRaising(false)} />}
    {open && <div id={detailsId} className="mt-2 space-y-2 border-l border-panel-border pl-2 text-[12px]">
      <p className="whitespace-pre-wrap break-words text-foreground wrap-anywhere">{goal.objective}</p>
      {goal.successCriteria.length > 0 && <div>
        <p className="font-mono text-[12px] uppercase tracking-wide text-text-dim">{t("Başarı ölçütleri")}</p>
        <ol data-goal-criteria="" className="mt-0.5 list-decimal space-y-0.5 pl-5 text-muted-foreground">
          {goal.successCriteria.map((criterion, index) => <li key={index} className="break-words wrap-anywhere">{criterion}</li>)}
        </ol>
      </div>}
      {goal.lastEvidence.length > 0 && <div>
        <p className="font-mono text-[12px] uppercase tracking-wide text-text-dim">{t("Kanıt")}</p>
        <ul data-goal-evidence="" className="mt-0.5 list-disc space-y-0.5 pl-5 text-muted-foreground">
          {goal.lastEvidence.map((evidence, index) => <li key={index} className="break-words wrap-anywhere">{evidence}</li>)}
        </ul>
      </div>}
      {note && !noteUnder && <p className="break-words text-muted-foreground wrap-anywhere">
        <span className="font-mono text-[12px] uppercase tracking-wide text-text-dim">{t("Not")}{" "}</span>{note}</p>}
      <p className="font-mono text-[12px] tabular-nums text-text-dim">{t("Geçen süre: {elapsedSeconds}", { elapsedSeconds: elapsedText(goal.elapsedSeconds) })}</p>
    </div>}
  </section>;
}

function ClearConfirm({ busy, onCancel, onClear }: { busy: boolean; onCancel: () => void; onClear: () => void }) {
  const cancel = useRef<HTMLButtonElement>(null);
  useEffect(() => { cancel.current?.focus(); }, []);
  return <div role="group" aria-label={t("Hedefi temizleme onayı")} className="mt-1.5 flex flex-wrap items-center gap-2 text-[12px]">
    <span className="text-foreground">{t("Hedef temizlensin mi?")}</span>
    <span className="text-text-dim">{t("Sürdürme durur; hedef geri gelmez.")}</span>
    <span className="ml-auto flex items-center gap-1">
      <button ref={cancel} type="button" onClick={onCancel} className={actionButton}>{t("Vazgeç")}</button>
      <button type="button" disabled={busy} onClick={onClear}
        className="inline-flex h-6 items-center rounded-[3px] border border-error/40 px-2 text-[12px] text-error hover:bg-error/10 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:opacity-50">{t("Temizle")}</button>
    </span>
  </div>;
}

const wholeNumber = (value: string): number | null => /^\d+$/.test(value.trim()) ? Number(value.trim()) : null;

// The budget's two numbers, as they are now; only what the person changed is sent. A token budget can be given or
// changed here, not taken away (the gateway refuses that under a ceiling, and it is the person's way out of no limit).
function BudgetForm({ goal, controls, onDone }: { goal: ChatGoal; controls: ChatGoalControls; onDone: () => void }) {
  const [turns, setTurns] = useState(String(goal.maxTurns));
  const [tokens, setTokens] = useState(goal.tokenBudget === null ? "" : String(goal.tokenBudget));
  const turnsId = useId();
  const tokensId = useId();
  const turnsCeiling = controls.limits?.maxTurnsCeiling ?? null;
  const tokenCeiling = controls.limits?.tokenBudgetCeiling ?? null;
  const turnsValue = wholeNumber(turns);
  const tokensValue = tokens.trim() === "" ? null : wholeNumber(tokens);
  let problem: string | null = null;
  if (turnsValue === null || turnsValue < 1) problem = t("Tur sınırı 1 ya da daha büyük bir tam sayı olmalı.");
  else if (turnsCeiling !== null && turnsValue > turnsCeiling) problem = t("Tur sınırı en çok {turnsCeiling} olabilir.", { turnsCeiling });
  else if (tokens.trim() !== "" && (tokensValue === null || tokensValue < 1)) problem = t("Token bütçesi 1 ya da daha büyük bir tam sayı olmalı.");
  else if (tokensValue !== null && tokenCeiling !== null && tokensValue > tokenCeiling) {
    problem = t("Token bütçesi en çok {goalTokens} token olabilir.", { goalTokens: formatGoalTokens(tokenCeiling) });
  }
  const change: ChatGoalBudget = {
    ...(turnsValue !== null && turnsValue !== goal.maxTurns ? { maxTurns: turnsValue } : {}),
    ...(tokensValue !== null && tokensValue !== goal.tokenBudget ? { tokenBudget: tokensValue } : {}),
  };
  const changed = Object.keys(change).length > 0;
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (problem || !changed || controls.busy) return;
    if (await controls.raise(change)) onDone();
  };
  return <form aria-label={t("Hedef bütçesi")} onSubmit={submit} className="mt-1.5 flex flex-wrap items-end gap-3 text-[12px]">
    <label htmlFor={turnsId} className="flex flex-col gap-0.5 text-[12px] text-text-dim">
      {t("Tur sınırı")}
      <input id={turnsId} name="max_turns" type="number" inputMode="numeric" min={1} max={turnsCeiling ?? undefined}
        value={turns} onChange={(event) => setTurns(event.target.value)} className={inputClass} />
    </label>
    <label htmlFor={tokensId} className="flex flex-col gap-0.5 text-[12px] text-text-dim">
      {t("Token bütçesi")}
      <input id={tokensId} name="token_budget" type="number" inputMode="numeric" min={1} max={tokenCeiling ?? undefined}
        placeholder={t("yok")} value={tokens} onChange={(event) => setTokens(event.target.value)} className={inputClass} />
    </label>
    <p className="pb-1 font-mono text-[12px] tabular-nums text-text-dim">
      {turnsCeiling !== null ? t("Tavan: {turnsCeiling} tur", { turnsCeiling }) : t("Tur tavanı yok")}
      {tokenCeiling !== null ? t(" · {goalTokens} token", { goalTokens: formatGoalTokens(tokenCeiling) }) : ""}
      {t(" · kullanılan {turnsUsed} tur, {tokensUsed} token", { turnsUsed: goal.turnsUsed, tokensUsed: formatGoalTokens(goal.tokensUsed) })}
    </p>
    <span className="ml-auto flex items-center gap-1 pb-0.5">
      <button type="button" onClick={onDone} className={actionButton}>{t("Vazgeç")}</button>
      <button type="submit" disabled={Boolean(problem) || !changed || controls.busy}
        className="inline-flex h-6 items-center rounded-[3px] border border-foreground bg-foreground px-2 text-[12px] text-background hover:bg-foreground/90 focus-visible:outline-none focus-visible:ring-1 focus-visible:ring-ring disabled:opacity-50">{t("Uygula")}</button>
    </span>
    {problem && <p role="alert" className="w-full text-[12px] text-warning">{problem}</p>}
  </form>;
}
