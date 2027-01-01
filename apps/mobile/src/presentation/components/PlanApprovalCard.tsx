import { useRef, useState } from 'react';
import { ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import type { DecideApproval } from '../../domain/chat-transport.ts';
import { font, sans } from '../font.ts';
import {
  DEFAULT_PLAN_CONTINUE_MODE, PLAN_CONTINUE_MODES, PLAN_NOTE_LIMIT, type PlanApprovalModel, type PlanContinueMode,
} from '../plan-approval-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { MarkdownText } from './MarkdownText.tsx';
import { Press } from './Motion.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';
import { Icon } from './Icon.tsx';

// Desktop components/app/plan-approval-card.tsx: the plan Claude proposed, waiting for a yes or no.
// Order and texts as there: header "Plan" + outcome; plan body (max-h 420); how to go on after a yes; [Reddet] [Onayla];
// "Reddet" opens an optional note with [Reddet] [Vazgeç]. `card.outcome` comes from the transcript once the
// answer is recorded; until then the buttons stay (a failed send shows `card.error` and can be retried).
const PLAN_MAX_HEIGHT = 420; // desktop :83 max-h-[420px]
const REVEAL_DELAY_MS = 250; // let the keyboard finish opening before the list scrolls

export function PlanApprovalCard({ card, onDecide, onReveal }: {
  card: PlanApprovalModel;
  onDecide?: DecideApproval;
  // Asks the list to bring this card's bottom into view (the note field opens the keyboard).
  onReveal?: () => void;
}) {
  const [mode, setMode] = useState<PlanContinueMode>(DEFAULT_PLAN_CONTINUE_MODE);
  const [modeOpen, setModeOpen] = useState(false);
  const [rejecting, setRejecting] = useState(false);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  const hasPlan = card.plan !== null;
  const modeLabel = PLAN_CONTINUE_MODES.find((option) => option.id === mode)!.label;

  const answer = (decision: 'once' | 'deny', options?: Parameters<DecideApproval>[2]) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(true);
    Promise.resolve(onDecide?.(card.approvalId, decision, options)).finally(() => {
      inFlight.current = false;
      setBusy(false);
    });
  };
  const outcomeColor = card.outcome === 'approved' ? colors.success : card.outcome === 'rejected' ? colors.error : null;

  return <View accessibilityLabel="Plan onayı" style={styles.card}>
    <View style={styles.head}>
      <Text style={styles.headLabel}>Plan</Text>
      {card.outcomeText && <View accessibilityRole="text" accessibilityLiveRegion="polite" style={styles.outcome}>
        {outcomeColor && <Icon name={card.outcome === 'approved' ? 'Check' : 'X'} size={18} color={outcomeColor} />}
        <Text style={styles.headLabel}>{card.outcomeText}</Text>
      </View>}
    </View>
    {hasPlan
      ? <ScrollView nestedScrollEnabled style={styles.plan}><MarkdownText text={card.plan!} /></ScrollView>
      : <Text style={[styles.plan, styles.missing]}>Plan metni alınamadı</Text>}
    {!card.outcome && <View style={styles.actions}>
      {!hasPlan && <Text style={styles.hint}>Plan görünmeden onaylanamaz. Reddedip modelden planı yeniden sunmasını isteyebilirsin.</Text>}
      {rejecting && <TextInput selectionColor={colors.foreground} accessibilityLabel="Ret notu" autoFocus multiline numberOfLines={2} editable={!busy}
        maxLength={PLAN_NOTE_LIMIT} value={note} onChangeText={setNote} placeholder="Neyi değiştirsin? (isteğe bağlı)"
        placeholderTextColor={colors.placeholder} style={styles.note}
        onFocus={() => { if (onReveal) setTimeout(onReveal, REVEAL_DELAY_MS); }} />}
      {card.error && <Text accessibilityRole="alert" style={styles.error}>{card.error}</Text>}
      {!rejecting && hasPlan && <Press label={`Devam kipi: ${modeLabel}`} disabled={busy} onPress={() => setModeOpen(true)} style={styles.mode}>
        <Text style={styles.hint}>Onaydan sonra</Text>
        <Text style={styles.modeName}>{modeLabel}</Text>
        <Icon name="ChevronDown" size={18} color={colors.mutedForeground} />
      </Press>}
      <View style={styles.buttons}>
        {rejecting ? <>
          <Button label="Vazgeç" variant="outline" style={styles.second} disabled={busy} onPress={() => { setRejecting(false); setNote(''); }} />
          <Button label="Reddet" style={styles.first} disabled={busy} onPress={() => answer('deny', { message: note })} />
        </> : <>
          <Button label="Reddet" variant="outline" style={styles.second} disabled={busy} onPress={() => setRejecting(true)} />
          <Button label="Onayla" style={styles.first} disabled={busy || !hasPlan} onPress={() => answer('once', { mode })} />
        </>}
      </View>
    </View>}
    <BottomSheet visible={modeOpen} title="Devam kipi" onClose={() => setModeOpen(false)}>
      <SheetGroup>{PLAN_CONTINUE_MODES.map((option) => <SheetRow key={option.id} label={option.label} selected={option.id === mode}
        onPress={() => { setMode(option.id); setModeOpen(false); }} />)}</SheetGroup>
    </BottomSheet>
  </View>;
}

const styles = StyleSheet.create({
  card: { backgroundColor: colors.surface, borderRadius: radius['2xl'], padding: spacing.lg, gap: spacing.md },
  head: { flexDirection: 'row', alignItems: 'center' },
  headLabel: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  outcome: { marginLeft: 'auto', flexDirection: 'row', alignItems: 'center', gap: 6 },
  plan: { maxHeight: PLAN_MAX_HEIGHT },
  missing: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  actions: { gap: spacing.md },
  hint: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  note: {
    minHeight: 76, textAlignVertical: 'top', color: colors.foreground, backgroundColor: colors.background, borderRadius: radius.lg,
    paddingHorizontal: 14, paddingVertical: spacing.md, fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
  mode: { minHeight: 36, flexDirection: 'row', alignItems: 'center', gap: 6 },
  modeName: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  buttons: { flexDirection: 'row', gap: 10 },
  second: { flex: 1 },
  first: { flex: 1.7 },
});
