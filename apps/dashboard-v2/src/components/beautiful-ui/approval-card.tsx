"use client";

import { useEffect, useRef, useState } from "react";
import { Button } from "./button";
import { AnswerField, leavesAnswerField } from "./answer-field";
import GlideMenu from "./glide-menu";
import { t as tr } from "@amadeus/chat-core/i18n";

/* ─────────────────────────────────────────────────────────
 * APPROVAL CARD (human-in-the-loop)
 * One question at a time, the step counter rolls like an
 * odometer, and the footer uses pill actions — a quiet Skip and
 * a dark Continue with a ⏎. Single-choice answers auto-advance;
 * multi-select waits.
 *
 * Amadeus: only the current question is drawn, and the card is
 * as tall as it is. Nothing measures it, clips it or fades it:
 * the upstream sliding track (a clipped viewport whose height and
 * transform followed measured offsets, each question fading in)
 * and the card's fade-up entrance are gone, because where the
 * page's animation timeline stood still or a measure was stale
 * the question shown was transparent or clipped away. Questions
 * and their options (label, description, header) come from props;
 * free text reaches the answer; the last question never sends by
 * itself and Send waits until every question has an answer; Skip
 * leaves a question unanswered; closing asks first. See README.md
 * for every deviation.
 * ───────────────────────────────────────────────────────── */

export type ApprovalOption = { label: string; description?: string };

export type ApprovalQuestion = {
  q: string;
  /** A short chip above the question. */
  header?: string;
  type: "radio" | "check";
  options: ApprovalOption[];
};

/** Per question: the picked option indexes and the free text. */
export type ApprovalAnswers = { picked: Record<number, number[]>; custom: Record<number, string> };

export type ApprovalLabels = {
  skip: string;
  continue: string;
  send: string;
  sending: string;
  customPlaceholder: string;
  customAria: (question: string) => string;
  multiHint: string;
  previous: string;
  next: string;
  close: string;
  closeConfirm: string;
  closeAction: string;
  cancel: string;
  counter: (current: number, total: number) => string;
  missing: (positions: number[]) => string;
};

const DEFAULT_LABELS: ApprovalLabels = {
  skip: tr("Geç"),
  continue: tr("Devam"),
  send: tr("Gönder"),
  sending: tr("Gönderiliyor…"),
  customPlaceholder: tr("Diğer…"),
  customAria: (question) => tr("{question} için kendi cevabın", { question }),
  multiHint: tr("Birden çok seçebilirsin."),
  previous: tr("Önceki soru"),
  next: tr("Sonraki soru"),
  close: tr("Soruyu kapat"),
  closeConfirm: tr("Soru yanıtlanmadan kapatılsın mı?"),
  closeAction: tr("Yanıtlamadan kapat"),
  cancel: tr("Vazgeç"),
  counter: (current, total) => tr("Soru {current} / {total}", { current, total }),
  missing: (positions) => tr("Göndermek için {positions}. soruyu da yanıtla", { positions: positions.join(", ") }),
};

const ROLL_MS = 400;
/** A single choice moves on by itself this long after the pick, so the pick is seen first. */
const AUTO_ADVANCE_MS = 480;

/* odometer digits — each character that changes rolls up (or down) */
function RollingDigits({ value }: { value: string }) {
  const prevRef = useRef(value);
  const [oldVal, setOldVal] = useState(value);
  const [newVal, setNewVal] = useState(value);
  const [rolling, setRolling] = useState(false);
  const [shifted, setShifted] = useState(false);
  const [dir, setDir] = useState<"up" | "down">("up");

  useEffect(() => {
    if (prevRef.current === value) return;
    const from = prevRef.current;
    prevRef.current = value;
    const fromN = parseInt(from, 10);
    const toN = parseInt(value, 10);
    setDir(Number.isFinite(fromN) && Number.isFinite(toN) && toN < fromN ? "down" : "up");
    setOldVal(from);
    setNewVal(value);
    setRolling(true);
    setShifted(false);

    let raf2 = 0;
    const raf1 = requestAnimationFrame(() => {
      raf2 = requestAnimationFrame(() => setShifted(true));
    });
    const done = setTimeout(() => {
      setRolling(false);
      setOldVal(value);
      setShifted(false);
    }, ROLL_MS);

    return () => {
      cancelAnimationFrame(raf1);
      cancelAnimationFrame(raf2);
      clearTimeout(done);
    };
  }, [value]);

  const chars = rolling ? newVal : oldVal;

  return (
    <>
      {Array.from({ length: chars.length }, (_, i) => {
        const o = oldVal[i] ?? "";
        const n = chars[i] ?? "";
        if (!rolling || o === n) {
          return <span key={`${i}-${n}`}>{n}</span>;
        }
        const top = dir === "down" ? n : o;
        const bottom = dir === "down" ? o : n;
        const restY = dir === "down" ? "0" : "-1em";
        const startY = dir === "down" ? "-1em" : "0";
        return (
          <span
            key={`${i}-${o}-${n}-${dir}`}
            style={{ display: "inline-block", position: "relative", overflow: "hidden", height: "1em", lineHeight: "1em", verticalAlign: "-0.05em" }}
          >
            <span
              style={{
                display: "flex",
                flexDirection: "column",
                transition: "transform 350ms cubic-bezier(0.4, 0, 0.2, 1)",
                transform: `translateY(${shifted ? restY : startY})`,
              }}
            >
              <span style={{ height: "1em", lineHeight: "1em" }}>{top}</span>
              <span style={{ height: "1em", lineHeight: "1em" }}>{bottom}</span>
            </span>
          </span>
        );
      })}
    </>
  );
}

function Ico({ path, size = 14, sw = 2 }: { path: React.ReactNode; size?: number; sw?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={sw} strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      {path}
    </svg>
  );
}

const answered = (answers: ApprovalAnswers, index: number) =>
  (answers.picked[index]?.length ?? 0) > 0 || Boolean(answers.custom[index]?.trim());

export default function ApprovalCard({
  questions,
  labels,
  onSubmitted,
  onAnswerChange,
  onDismiss,
  busy = false,
  error,
  customMaxLength,
  className,
}: {
  questions: ApprovalQuestion[];
  labels?: Partial<ApprovalLabels>;
  /** Send: called only when every question has an answer. */
  onSubmitted?: (answers: ApprovalAnswers) => void;
  onAnswerChange?: (questionIndex: number, answer: number[], custom: string) => void;
  /** Close without answering (after the card asked to confirm). Without it there is no close button. */
  onDismiss?: () => void;
  /** A send or close is on its way: every control waits. */
  busy?: boolean;
  /** Shown above the footer (e.g. the send failed). */
  error?: string | null;
  customMaxLength?: number;
  className?: string;
}) {
  const t = { ...DEFAULT_LABELS, ...labels };
  const [qi, setQi] = useState(0);
  const [answers, setAnswers] = useState<ApprovalAnswers>({ picked: {}, custom: {} });
  const [confirmClose, setConfirmClose] = useState(false);

  const rootRef = useRef<HTMLDivElement | null>(null);
  const advanceTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  // The one question drawn (the current one).
  const questionRef = useRef<HTMLDivElement | null>(null);
  // The step was taken while the reader was on the question that left: focus goes on to the new one.
  const focusFollows = useRef(false);

  const single = questions.length === 1;
  const last = qi === questions.length - 1;
  const hasAnswer = answered(answers, qi);
  const missing = questions.map((_, index) => index).filter((index) => !answered(answers, index));
  const complete = missing.length === 0;

  // Only the current question is in the DOM, so the focused row leaves with its question: whether the reader was on it
  // is read before the step, and the new question's tab stop takes the focus after it.
  const focusInQuestion = () => {
    const root = rootRef.current;
    const focused = typeof document === "undefined" ? null : document.activeElement;
    return Boolean(root && focused instanceof HTMLElement && root.contains(focused) && focused.closest("[data-approval-question]"));
  };

  useEffect(() => {
    if (!focusFollows.current) return;
    focusFollows.current = false;
    // The group's tab stop: a single choice's picked option (or its first), a multi-select's first option.
    questionRef.current?.querySelector<HTMLElement>('button[data-menu-row][tabindex="0"], [data-menu-row] textarea')?.focus();
  }, [qi]);

  useEffect(() => () => { if (advanceTimer.current) clearTimeout(advanceTimer.current); }, []);

  const goTo = (next: number) => {
    if (advanceTimer.current) clearTimeout(advanceTimer.current);
    const to = Math.min(Math.max(next, 0), questions.length - 1);
    if (to === qi) return;
    focusFollows.current = focusInQuestion();
    setQi(to);
  };

  const send = () => {
    if (advanceTimer.current) clearTimeout(advanceTimer.current);
    if (busy || !complete) return;
    onSubmitted?.(answers);
  };

  const advance = () => {
    if (last) send();
    else goTo(qi + 1);
  };

  const setAnswer = (index: number, picked: number[], custom: string) => {
    setAnswers((current) => ({ picked: { ...current.picked, [index]: picked }, custom: { ...current.custom, [index]: custom } }));
    onAnswerChange?.(index, picked, custom);
  };

  const toggle = (index: number) => {
    if (busy) return;
    const type = questions[qi].type;
    const picked = answers.picked[qi] ?? [];
    const next = type === "radio"
      ? [index]
      : picked.includes(index)
        ? picked.filter((item) => item !== index)
        : [...picked, index];
    // A single choice replaces the free text; a multi-select keeps it beside the picks.
    setAnswer(qi, next, type === "radio" ? "" : answers.custom[qi] ?? "");
    if (type === "radio") {
      if (advanceTimer.current) clearTimeout(advanceTimer.current);
      // Single-choice answers move on by themselves, but the last question waits for an explicit Send.
      // Every other step (goTo, an arrow, typing) clears this timer, so when it fires the card is still on `qi`.
      if (!last) advanceTimer.current = setTimeout(() => goTo(qi + 1), AUTO_ADVANCE_MS);
    }
  };

  // An arrow key in a single-choice group picks the option it lands on, like a native radio group, but never moves on
  // by itself (the reader is still looking) and never throws away free text already typed: then it only moves focus.
  const pickByArrow = (index: number) => {
    if (busy || questions[qi].type !== "radio" || answers.custom[qi]?.trim()) return;
    if (advanceTimer.current) clearTimeout(advanceTimer.current);
    setAnswer(qi, [index], "");
  };

  // Skip leaves the question unanswered and moves on.
  const skip = () => {
    setAnswer(qi, [], "");
    goTo(qi + 1);
  };

  const onKeyDown = (event: React.KeyboardEvent<HTMLDivElement>) => {
    if (event.key === "Escape") {
      if (!onDismiss || busy) return;
      event.preventDefault();
      setConfirmClose((current) => !current);
      return;
    }
    const target = event.target as HTMLElement;
    const inText = target instanceof HTMLTextAreaElement;
    // In a single-choice group ←/→ walk the options as ↑/↓ do (radio group); in a multi-select they change the question.
    const radioSideways = !inText && questions[qi]?.type === "radio" && (event.key === "ArrowRight" || event.key === "ArrowLeft");
    if (event.key === "ArrowDown" || event.key === "ArrowUp" || radioSideways) {
      // Inside a multi-line answer the arrows move the caret; they leave the field from its first or last line.
      if (inText && !leavesAnswerField(target, event.key as "ArrowUp" | "ArrowDown")) return;
      const rows = [...(questionRef.current?.querySelectorAll<HTMLElement>("button[data-menu-row], [data-menu-row] textarea") ?? [])];
      const at = rows.indexOf(target);
      if (at < 0) return;
      event.preventDefault();
      // The free text is the group's last stop; the walk wraps at both ends.
      const next = rows[(at + (event.key === "ArrowDown" || event.key === "ArrowRight" ? 1 : -1) + rows.length) % rows.length];
      next?.focus();
      const option = Number(next?.dataset.optionIndex);
      if (Number.isInteger(option)) pickByArrow(option);
      return;
    }
    if (!single && !inText && (event.key === "ArrowRight" || event.key === "ArrowLeft")) {
      event.preventDefault();
      goTo(qi + (event.key === "ArrowRight" ? 1 : -1));
    }
  };

  const question = questions[qi]!;
  const picked = answers.picked[qi] ?? [];
  const custom = answers.custom[qi] ?? "";
  // Roving tab stop of a single-choice group: Tab enters on the picked option, or the first one.
  const tabStop = question.type === "radio" ? picked[0] ?? 0 : undefined;

  return (
    <div ref={rootRef} className={`w-full ${className ?? "max-w-80"}`} onKeyDown={onKeyDown}>
      {/* no entrance motion: the card is drawn opaque from its first frame */}
      <div className="relative overflow-hidden rounded-card bg-surface shadow-card">
        {onDismiss && (
          <button
            type="button"
            aria-label={t.close}
            aria-expanded={confirmClose}
            disabled={busy}
            onClick={() => setConfirmClose((current) => !current)}
            className="primitive-icon-button absolute right-2.5 top-2.5 z-10 text-ink-3 transition-colors duration-100 hover:bg-hover hover:text-ink disabled:opacity-50"
          >
            <Ico size={14} sw={2.2} path={<path d="M18 6L6 18M6 6l12 12" />} />
          </button>
        )}
        <div className="primitive-card-pad">
          {/* the question itself is the heading; only the current one is drawn, at its own height: a step swaps it at
              once, nothing slides, fades or clips it */}
          <div aria-live="polite">
            <div
              // A fresh group per step, so the hover layer and the field start clean on the new question.
              key={qi}
              data-approval-question={qi}
              ref={questionRef}
              role={question.type === "radio" ? "radiogroup" : "group"}
              aria-label={question.q}
            >
              {question.header && (
                <span className="mb-1.5 inline-flex h-5 max-w-full items-center truncate rounded-chip bg-field px-1.5 text-[12px] font-medium text-ink-3 shadow-hairline">
                  {question.header}
                </span>
              )}
              <div className="pr-7 text-[14px] font-medium text-ink wrap-anywhere">{question.q}</div>
              {question.type === "check" && <p className="mt-0.5 text-[12px] text-ink-3">{t.multiHint}</p>}
              <GlideMenu className="mt-2.5 flex flex-col gap-1" highlightClassName="inset-x-0 rounded-control bg-hover">
                {question.options.map((option, i) => {
                  const on = picked.includes(i);
                  return (
                    <button
                      key={`${i}-${option.label}`}
                      type="button"
                      data-menu-row
                      data-option-index={i}
                      role={question.type === "radio" ? "radio" : "checkbox"}
                      aria-checked={on}
                      disabled={busy}
                      tabIndex={tabStop === undefined || tabStop === i ? 0 : -1}
                      onClick={() => toggle(i)}
                      className={`relative z-10 flex gap-1.5 rounded-control pl-1 pr-2 py-1 text-left transition-colors duration-100 ${option.description ? "items-start" : "items-center"}`}
                    >
                      <span
                        className={`flex size-4 shrink-0 items-center justify-center transition-colors duration-200
                          ${question.type === "radio" ? "rounded-full" : "rounded-sm"}
                          ${on ? "bg-ink text-canvas" : "shadow-[inset_0_0_0_1.5px_var(--line-strong)] text-transparent"}`}
                      >
                        {question.type === "radio" ? (
                          <span className="size-1.5 rounded-full bg-canvas transition-transform duration-200" style={{ transform: on ? "scale(1)" : "scale(0)" }} />
                        ) : (
                          <svg aria-hidden width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round"><path d="M20 6L9 17l-5-5" /></svg>
                        )}
                      </span>
                      <span className="min-w-0">
                        <span className={`block text-[13px] leading-4 transition-colors duration-200 wrap-anywhere ${on ? "text-ink" : "text-ink-2"}`}>
                          {option.label}
                        </span>
                        {option.description && (
                          <span className="mt-0.5 block text-[12px] leading-4 text-ink-3 wrap-anywhere">{option.description}</span>
                        )}
                      </span>
                    </button>
                  );
                })}
                <label data-menu-row className="relative z-10 flex items-center gap-1.5 rounded-control pl-1 pr-2 py-1 transition-colors duration-100">
                  <AnswerField
                    value={custom}
                    disabled={busy}
                    maxLength={customMaxLength}
                    onChange={(event) => {
                      // Free text replaces a single choice and joins a multi-select's picks.
                      setAnswer(qi, question.type === "radio" ? (event.target.value.trim() ? [] : picked) : picked, event.target.value);
                      if (question.type === "radio" && advanceTimer.current) clearTimeout(advanceTimer.current);
                    }}
                    onSubmit={() => { if (hasAnswer) advance(); }}
                    placeholder={t.customPlaceholder}
                    aria-label={t.customAria(question.q)}
                    className="min-w-0 flex-1 bg-transparent pl-1.5 text-[13px] text-ink outline-none placeholder:text-ink-3"
                  />
                </label>
              </GlideMenu>
            </div>
          </div>
          {last && !single && missing.some((index) => index !== qi) && (
            <p className="mt-2 text-[12px] text-ink-3">{t.missing(missing.map((index) => index + 1))}</p>
          )}
          {error && <p role="alert" className="mt-2 text-[12px] leading-4 text-red">{error}</p>}
        </div>

        {/* footer — step nav (rolling counter) + pill actions; closing asks first */}
        {confirmClose ? (
          <div className="primitive-card-footer flex items-center justify-between gap-3 border-t border-line">
            <span className="min-w-0 pl-1 text-[13px] text-ink-2">{t.closeConfirm}</span>
            <div className="-mr-0.5 flex shrink-0 items-center gap-1.5">
              <Button variant="ghost" size="sm" disabled={busy} onClick={() => setConfirmClose(false)}>
                {t.cancel}
              </Button>
              <Button variant="primary" size="sm" disabled={busy} onClick={() => onDismiss?.()}>
                {t.closeAction}
              </Button>
            </div>
          </div>
        ) : (
          <div className={`primitive-card-footer flex items-center gap-3 ${single ? "justify-end" : "justify-between"}`}>
            {!single && (
              <div className="flex items-center gap-1 text-ink-3">
                <button
                  type="button"
                  aria-label={t.previous}
                  disabled={qi <= 0}
                  onClick={() => goTo(qi - 1)}
                  className="flex size-[18px] items-center justify-center rounded-sm transition-colors duration-100 enabled:hover:text-ink disabled:opacity-30"
                >
                  <Ico size={14} path={<path d="M18 15l-6-6-6 6" />} />
                </button>
                <span className="inline-flex items-center text-[12px] font-medium tabular-nums text-ink-3" style={{ letterSpacing: "-0.1px", lineHeight: 1 }}>
                  <span aria-hidden className="inline-flex items-center"><RollingDigits value={`${qi + 1} / ${questions.length}`} /></span>
                  <span data-approval-counter="" className="sr-only">{t.counter(qi + 1, questions.length)}</span>
                </span>
                <button
                  type="button"
                  aria-label={t.next}
                  disabled={last}
                  onClick={() => goTo(qi + 1)}
                  className="flex size-[18px] items-center justify-center rounded-sm transition-colors duration-100 enabled:hover:text-ink disabled:opacity-30"
                >
                  <Ico size={14} path={<path d="M6 9l6 6 6-6" />} />
                </button>
              </div>
            )}

            <div className="-mr-0.5 flex items-center gap-1.5">
              {!last && (
                <Button variant="ghost" size="sm" disabled={busy} onClick={skip}>
                  {t.skip}
                </Button>
              )}
              <Button variant="accent" size="sm" disabled={busy || (last ? !complete : !hasAnswer)} onClick={advance}>
                {last ? (busy ? t.sending : t.send) : t.continue}
              </Button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
