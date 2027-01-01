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
  const outcomeIcon = card.outcome === 'answered' ? <Icon name="Check" size={18} color={colors.success} />
    : card.outcome === 'dismissed' ? <Icon name="X" size={18} color={colors.textDim} /> : null;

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
              return <TouchableOpacity key={option.label} disabled={busy} style={[styles.option, on && styles.chosen]}
                accessibilityRole={check ? 'checkbox' : 'radio'} accessibilityState={{ checked: on, disabled: busy }}
                accessibilityLabel={option.label} onPress={() => update(index, toggleQuestionOption(question, draft, option.label))}>
                <Icon name={on ? 'CircleCheck' : check ? 'Square' : 'Circle'} size={22} color={on ? colors.foreground : colors.textDim} />
                <View style={styles.optionText}>
                  <Text style={styles.optionLabel}>{option.label}</Text>
                  {option.description !== '' && <Text style={styles.hint}>{option.description}</Text>}
                </View>
              </TouchableOpacity>;
            })}
            <TouchableOpacity disabled={busy} style={[styles.option, draft.otherOn && styles.chosen]} accessibilityRole={check ? 'checkbox' : 'radio'}
              accessibilityState={{ checked: draft.otherOn, disabled: busy }} accessibilityLabel="Diğer"
              onPress={() => update(index, toggleQuestionOther(question, draft))}>
              <Icon name={draft.otherOn ? 'CircleCheck' : check ? 'Square' : 'Circle'} size={22}
                color={draft.otherOn ? colors.foreground : colors.textDim} />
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
        <Button label="Kapat" accessibilityLabel="Yanıtlamadan kapat" variant="outline" disabled={busy} style={styles.close} onPress={() => send({ dismissed: true })} />
        <Button label="Gönder" disabled={busy || !body} style={styles.send} onPress={() => { if (body) send(body); }} />
      </View>
    </View>}
  </View>;
}

const styles = StyleSheet.create({
  card: { backgroundColor: colors.surface, borderRadius: radius['2xl'], padding: spacing.lg, gap: spacing.md },
  head: { flexDirection: 'row', alignItems: 'center' },
  headLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  outcome: { marginLeft: 'auto', flexDirection: 'row', alignItems: 'center', gap: 6 },
  body: { gap: spacing.lg },
  question: { gap: 10 },
  questionHead: { gap: 2 },
  chip: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  questionText: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  answer: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  option: { flexDirection: 'row', alignItems: 'center', gap: 12, minHeight: 50, borderRadius: radius.lg, backgroundColor: colors.background, paddingHorizontal: 14, paddingVertical: 10 },
  chosen: { backgroundColor: colors.pickerSelected },
  optionText: { flex: 1 },
  optionLabel: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 23 },
  hint: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  input: {
    minHeight: 76, textAlignVertical: 'top', color: colors.foreground, backgroundColor: colors.background, borderRadius: radius.lg,
    paddingHorizontal: 14, paddingVertical: spacing.md, fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
  actions: { gap: spacing.sm },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  buttons: { flexDirection: 'row', gap: 10 },
  close: { flex: 1 },
  send: { flex: 1.7 },
});
