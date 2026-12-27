import { useRef, useState, type ReactNode } from "react";
// The vendored Beautiful UI card; the app's own ApprovalCard (tool permission) lives in message-parts.
import QuestionStepsCard, { type ApprovalAnswers } from "@/components/beautiful-ui/approval-card";
import RecommendationCard, { type RecommendationChoice, type RecommendationOption } from "@/components/beautiful-ui/recommendation-card";
import { useAttachmentEnv } from "@/lib/attachment-env";
import { answerQuestion, rememberQuestion, settledQuestion, type QuestionReplyBody, type QuestionSent } from "@/lib/question-answer";
import { recommendedQuestion, stripRecommendationMark } from "@/lib/question-recommendation";
import type { TranscriptItem } from "@/lib/transcript";
import {
  QUESTION_MAX_ANSWER_CHARS, answerText, emptyQuestionDraft, parseQuestions, questionAnswerBody, questionSummary,
  type Question, type QuestionDraft, type QuestionOutcome,
} from "@amadeus/chat-core/question";
import { t } from "@amadeus/chat-core/i18n";

// The model's question (AskUserQuestion, H2.9b), drawn with Beautiful UI. Pending, it is answered one question at a
// time on the Approval Card, or, when it is one single-select question whose first option the model marked
// "(Önerilen)", on the Recommendation Card. Answered or closed, it is a read-only summary; withdrawn (the turn ended
// or the CLI let go of the call), it says so. Both cards share one sender (useQuestionReply).

const CARD_WIDTH = "max-w-110";

function HeaderChip({ header }: { header: string }) {
  if (!header) return null;
  return <span className="inline-flex h-5 max-w-full items-center truncate rounded-chip bg-field px-1.5 text-[12px] font-medium text-ink-3 shadow-hairline">{header}</span>;
}

const CheckMark = <svg aria-hidden width="11" height="11" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round"><path d="M20 6L9 17l-5-5" /></svg>;
const CrossMark = <svg aria-hidden width="10" height="10" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="3" strokeLinecap="round"><path d="M18 6L6 18M6 6l12 12" /></svg>;

// The status pill: the Approval Card's "sent" pill for an answer, a quiet one for the other endings.
function StatusPill({ outcome, gone }: { outcome: QuestionOutcome | null; gone: boolean }) {
  const answered = !gone && outcome && !outcome.dismissed;
  const text = gone ? t("Soru iptal edildi") : !outcome ? t("Yanıt bekleniyor") : outcome.dismissed ? t("Yanıtlanmadan kapatıldı") : t("Yanıtlandı");
  return <span role="status" className={`inline-flex items-center gap-1.5 rounded-full py-1 pr-2.5 text-[13px] font-medium ${
    answered ? "bg-green-tint pl-1 text-green" : outcome ? "bg-hover-2 pl-1 text-ink-2" : "bg-hover-2 pl-2.5 text-ink-2"}`}>
    {answered && <span className="flex size-4.5 items-center justify-center rounded-full bg-green text-primary-foreground">{CheckMark}</span>}
    {!gone && outcome?.dismissed && <span className="flex size-4.5 items-center justify-center rounded-full bg-line-strong text-ink">{CrossMark}</span>}
    {text}
  </span>;
}

function CardScope({ children }: { children: ReactNode }) {
  return <section data-question-card="" aria-label={t("Soru")} className="bui w-full min-w-0">{children}</section>;
}

function QuestionSummary({ questions, outcome, gone }: { questions: Question[]; outcome: QuestionOutcome | null; gone: boolean }) {
  return <CardScope>
    <div className={`w-full overflow-hidden rounded-card bg-surface shadow-card ${CARD_WIDTH}`}>
      <div className="primitive-card-pad flex flex-col gap-3">
        {questions.map((question) => {
          const answer = outcome && !outcome.dismissed ? answerText(outcome.answers[question.question]) : "";
          return <div key={question.question} className="flex min-w-0 flex-col items-start gap-1">
            <HeaderChip header={question.header} />
            <p className="m-0 text-[13px] leading-5 text-ink-2 wrap-anywhere">{question.question}</p>
            {answer && <p data-question-answer="" className="m-0 text-[13px] font-medium leading-5 text-ink wrap-anywhere">{answer}</p>}
          </div>;
        })}
      </div>
      <div className="primitive-card-footer flex items-center border-t border-line">
        <StatusPill outcome={outcome} gone={gone} />
      </div>
    </div>
  </CardScope>;
}

/** A finished question read back from the saved transcript (the AskUserQuestion tool item). */
export function QuestionToolPanel({ item }: { item: TranscriptItem }) {
  const summary = questionSummary(item);
  if (!summary) return null;
  return <QuestionSummary questions={summary.questions} outcome={summary.outcome} gone={false} />;
}

function sentOutcome(sent: QuestionSent | null): QuestionOutcome | null {
  if (!sent || "gone" in sent) return null;
  return "dismissed" in sent ? { answers: {}, dismissed: true } : { answers: sent.answers, dismissed: false };
}

/** The live question's state and its one sender, shared by both cards. */
function useQuestionReply(item: TranscriptItem) {
  const env = useAttachmentEnv();
  const approvalId = item.approvalId ?? "";
  const [sent, setSent] = useState<QuestionSent | null>(() => settledQuestion(approvalId));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inFlight = useRef(false);

  const decided = questionSummary(item)?.outcome ?? null;
  const gone = item.decision === "canceled" || (!decided && sent !== null && "gone" in sent);
  const outcome = decided ?? sentOutcome(sent);

  const send = async (reply: QuestionReplyBody) => {
    // A second click while the first is on its way would be a second answer.
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true); setError(null);
    try {
      const result = await answerQuestion(approvalId, reply, env);
      const next: QuestionSent = result === "gone" ? { gone: true } : reply;
      rememberQuestion(approvalId, next);
      setSent(next);
    } catch (failure) {
      setError(failure instanceof Error && failure.message ? failure.message : t("Cevap gönderilemedi. Yeniden dene."));
    }
    inFlight.current = false;
    setBusy(false);
  };
  return { outcome, gone, busy, error, send };
}

/** The card's picks and free text as the model's drafts. */
function stepDrafts(questions: Question[], answers: ApprovalAnswers): QuestionDraft[] {
  return questions.map((question, index) => {
    const other = answers.custom[index] ?? "";
    return {
      ...emptyQuestionDraft(),
      picked: (answers.picked[index] ?? []).flatMap((at) => question.options[at] ? [question.options[at]!.label] : []),
      other, otherOn: Boolean(other.trim()),
    };
  });
}

function RecommendedQuestion({ question, busy, error, onSend }: {
  question: Question; busy: boolean; error: string | null; onSend: (reply: QuestionReplyBody) => void;
}) {
  const options = question.options.map((option, index): RecommendationOption => {
    const shown = stripRecommendationMark(option.label) ?? option.label;
    return {
      key: String(index), short: shown,
      body: <>
        <span className="font-medium text-ink">{shown}</span>
        {option.description && <span className="mt-0.5 block">{option.description}</span>}
      </>,
      // The model's mark is the only judgement there is; no confidence is made up for the meter.
      ...(index === 0 ? { label: t("Önerilen") } : {}),
    };
  });
  const accept = (choice: RecommendationChoice) => {
    const draft: QuestionDraft = "custom" in choice
      ? { picked: [], other: choice.custom, otherOn: true }
      : { ...emptyQuestionDraft(), picked: [question.options[Number(choice.key)]?.label ?? ""] };
    const body = questionAnswerBody([question], [draft]);
    if (body) onSend(body);
  };
  return <RecommendationCard title={question.question} header={question.header || undefined} options={options}
    className={CARD_WIDTH} allowCustom customMaxLength={QUESTION_MAX_ANSWER_CHARS}
    busy={busy} error={error} onAccept={accept} onDismiss={() => onSend({ dismissed: true })} />;
}

/** The live question card. */
export function QuestionCard({ item }: { item: TranscriptItem }) {
  const questions = parseQuestions(item.input) ?? [];
  const { outcome, gone, busy, error, send } = useQuestionReply(item);
  if (questions.length === 0) return null;
  if (outcome || gone) return <QuestionSummary questions={questions} outcome={outcome} gone={gone} />;

  const recommended = recommendedQuestion(questions);
  return <CardScope>
    {recommended
      ? <RecommendedQuestion question={recommended} busy={busy} error={error} onSend={(reply) => { void send(reply); }} />
      : <QuestionStepsCard className={CARD_WIDTH} busy={busy} error={error} customMaxLength={QUESTION_MAX_ANSWER_CHARS}
        questions={questions.map((question) => ({
          q: question.question, header: question.header || undefined,
          type: question.multiSelect ? "check" : "radio",
          options: question.options.map((option) => ({ label: option.label, description: option.description || undefined })),
        }))}
        onSubmitted={(answers) => {
          // The card sends only a full set; the model's rules (one value, length) still decide the body.
          const body = questionAnswerBody(questions, stepDrafts(questions, answers));
          if (body) void send(body);
        }}
        onDismiss={() => { void send({ dismissed: true }); }} />}
  </CardScope>;
}
