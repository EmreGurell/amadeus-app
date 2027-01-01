import { useRef, useState } from 'react';
import { StyleSheet, Text, TextInput, TouchableOpacity, View } from 'react-native';
import {
  QUESTION_MAX_ANSWER_CHARS, emptyQuestionDraft, questionAnswerBody, toggleQuestionOption, toggleQuestionOther,
  type QuestionDraft,
} from '@amadeus/chat-core';
import type { AnswerQuestion } from '../../domain/chat-transport.ts';
import { font, sans } from '../font.ts';
import type { QuestionCardModel } from '../question-card-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { Button } from './Button.tsx';
import { Icon } from './Icon.tsx';

// Desktop components/app/question-card.tsx: the model's question, in the plan card's style. Header "Soru" + outcome;
// per question a header chip, the question, its options (radio, or check boxes for a multi-select one) and "Diğer…"
// with a free-text field; [Gönder] [Yanıtlamadan kapat]. Answered, dismissed or withdrawn, it is a read-only summary.
const REVEAL_DELAY_MS = 250;

export function QuestionCard({ card, onAnswer, onReveal }: {
  card: QuestionCardModel;
  onAnswer?: AnswerQuestion;
  onReveal?: () => void;
}) {
  const [drafts, setDrafts] = useState<QuestionDraft[]>(() => card.questions.map(() => emptyQuestionDraft()));
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const body = questionAnswerBody(card.questions, drafts);
  const send = (reply: Parameters<AnswerQuestion>[1]) => {
    // A second tap while the first is on its way would be a second answer.
    if (inFlight.current || !card.approvalId) return;
    inFlight.current = true;
    setBusy(true);
    Promise.resolve(onAnswer?.(card.approvalId, reply)).finally(() => {
      inFlight.current = false;
      setBusy(false);
    });
  };
  const update = (index: number, next: QuestionDraft) => setDrafts((current) => current.map((draft, at) => at === index ? next : draft));
  const open = card.outcome === null && card.approvalId !== null;
  const outcomeIcon = card.outcome === 'answered' ? <Icon name="Check" size={13} color={colors.success} strokeWidth={2} />
    : card.outcome === 'dismissed' ? <Icon name="X" size={13} color={colors.textDim} strokeWidth={2} /> : null;

  return <View accessibilityLabel="Soru" style={styles.card}>
    <View style={styles.head}>
      <Text style={styles.headLabel}>Soru</Text>
      {card.outcomeText && <View accessibilityRole="text" accessibilityLiveRegion="polite" style={styles.outcome}>
        {outcomeIcon}<Text style={styles.headLabel}>{card.outcomeText}</Text>
      </View>}
    </View>
    <View style={styles.body}>
      {card.questions.map((question, index) => {
        const draft = drafts[index] ?? emptyQuestionDraft();
        const check = question.multiSelect;
        return <View key={question.question} style={styles.question}>
          <View style={styles.questionHead}>
            {question.header !== '' && <Text style={styles.chip}>{question.header}</Text>}
            <Text selectable style={styles.questionText}>{question.question}</Text>
          </View>
          {!open && card.answers[index] !== '' && <Text selectable style={styles.answer}>{card.answers[index]}</Text>}
          {open && <>
            {check && <Text style={styles.hint}>Birden çok seçebilirsin.</Text>}
            {question.options.map((option) => {
              const on = draft.picked.includes(option.label);
              return <TouchableOpacity key={option.label} disabled={busy} style={styles.option}
                accessibilityRole={check ? 'checkbox' : 'radio'} accessibilityState={{ checked: on, disabled: busy }}
                accessibilityLabel={option.label} onPress={() => update(index, toggleQuestionOption(question, draft, option.label))}>
                <Icon name={on ? 'CircleCheck' : check ? 'Square' : 'Circle'} size={16} color={on ? colors.foreground : colors.textDim} strokeWidth={2} />
                <View style={styles.optionText}>
                  <Text style={styles.optionLabel}>{option.label}</Text>
                  {option.description !== '' && <Text style={styles.hint}>{option.description}</Text>}
                </View>
              </TouchableOpacity>;
            })}
            <TouchableOpacity disabled={busy} style={styles.option} accessibilityRole={check ? 'checkbox' : 'radio'}
              accessibilityState={{ checked: draft.otherOn, disabled: busy }} accessibilityLabel="Diğer"
              onPress={() => update(index, toggleQuestionOther(question, draft))}>
              <Icon name={draft.otherOn ? 'CircleCheck' : check ? 'Square' : 'Circle'} size={16}
                color={draft.otherOn ? colors.foreground : colors.textDim} strokeWidth={2} />
              <Text style={styles.optionLabel}>Diğer…</Text>
            </TouchableOpacity>
            {draft.otherOn && <TextInput selectionColor={colors.foreground} accessibilityLabel={`${question.question} için kendi cevabın`} autoFocus multiline
              editable={!busy} maxLength={QUESTION_MAX_ANSWER_CHARS} value={draft.other} placeholder="Kendi cevabını yaz"
              placeholderTextColor={colors.placeholder} style={styles.input}
              onChangeText={(other) => update(index, { ...draft, other })}
              onFocus={() => { if (onReveal) setTimeout(onReveal, REVEAL_DELAY_MS); }} />}
          </>}
        </View>;
      })}
    </View>
    {open && <View style={styles.actions}>
      {card.error && <Text accessibilityRole="alert" style={styles.error}>{card.error}</Text>}
      <View style={styles.buttons}>
        <Button label="Gönder" disabled={busy || !body} onPress={() => { if (body) send(body); }} />
        <Button label="Yanıtlamadan kapat" variant="ghost" disabled={busy} onPress={() => send({ dismissed: true })} />
      </View>
    </View>}
  </View>;
}

// Desktop question-card.tsx / plan-approval-card.tsx: rounded-[10px] border-panel-border bg-surface-raised; header
// px-4 pt-3 11px medium text-dim; body px-4 py-2; chip 10px mono uppercase.
const styles = StyleSheet.create({
  card: { backgroundColor: colors.surfaceRaised, borderRadius: radius.lg, borderWidth: 1, borderColor: colors.panelBorder },
  head: { flexDirection: 'row', alignItems: 'center', paddingHorizontal: spacing.lg, paddingTop: spacing.md },
  headLabel: { color: colors.textDim, ...sans(typography.fontWeight.medium), fontSize: 11 },
  outcome: { marginLeft: 'auto', flexDirection: 'row', alignItems: 'center', gap: spacing.xs },
  body: { gap: spacing.md, paddingHorizontal: spacing.lg, paddingVertical: spacing.sm },
  question: { gap: spacing.xs },
  questionHead: { flexDirection: 'row', alignItems: 'flex-start', gap: spacing.sm },
  chip: {
    color: colors.textDim, fontFamily: font.mono, fontSize: 10, textTransform: 'uppercase', borderWidth: 1,
    borderColor: colors.panelBorder, borderRadius: 3, paddingHorizontal: 6, paddingVertical: 1, overflow: 'hidden',
  },
  questionText: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 20 },
  answer: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 20 },
  option: { flexDirection: 'row', alignItems: 'flex-start', gap: spacing.sm, minHeight: 36, paddingVertical: spacing.xs },
  optionText: { flex: 1 },
  optionLabel: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 20 },
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: 11, lineHeight: 16 },
  input: {
    minHeight: 56, textAlignVertical: 'top', color: colors.foreground, backgroundColor: colors.pickerInput, borderWidth: 1,
    borderColor: colors.pickerBorder, borderRadius: radius.lg, paddingHorizontal: spacing.md, paddingVertical: spacing.md,
    fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
  actions: { gap: spacing.sm, paddingHorizontal: spacing.lg, paddingBottom: spacing.md },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 16 },
  buttons: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: spacing.sm },
});
