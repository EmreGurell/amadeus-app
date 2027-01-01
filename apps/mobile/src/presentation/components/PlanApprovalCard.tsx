import { useRef, useState } from 'react';
import { ScrollView, StyleSheet, Text, TextInput, TouchableOpacity, View } from 'react-native';
import type { DecideApproval } from '../../domain/chat-transport.ts';
import { font, sans } from '../font.ts';
import {
  DEFAULT_PLAN_CONTINUE_MODE, PLAN_CONTINUE_MODES, PLAN_NOTE_LIMIT, type PlanApprovalModel, type PlanContinueMode,
} from '../plan-approval-model.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { MarkdownText } from './MarkdownText.tsx';
import { SheetRow } from './SheetRow.tsx';
import { Icon } from './Icon.tsx';

// Desktop components/app/plan-approval-card.tsx: the plan Claude proposed, waiting for a yes or no.
// Order and texts as there: header "Plan" + outcome; plan body (max-h 420); [Onayla | v] [Reddet] "Devam kipi: ...";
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
        {outcomeColor && <Icon name={card.outcome === 'approved' ? 'Check' : 'X'} size={13} color={outcomeColor} strokeWidth={2} />}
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
      <View style={styles.buttons}>
        {rejecting ? <>
          <Button label="Reddet" disabled={busy} onPress={() => answer('deny', { message: note })} />
          <Button label="Vazgeç" variant="outline" disabled={busy} onPress={() => { setRejecting(false); setNote(''); }} />
        </> : <>
          <View style={styles.group}>
            <Button label="Onayla" disabled={busy || !hasPlan} style={styles.groupStart} onPress={() => answer('once', { mode })} />
            <TouchableOpacity accessibilityRole="button" accessibilityLabel="Devam kipi" disabled={busy || !hasPlan}
              style={[styles.modeButton, styles.primary, styles.groupEnd, (busy || !hasPlan) && styles.disabled]}
              onPress={() => setModeOpen(true)}>
              <Icon name="ChevronDown" size={14} color={colors.primaryForeground} strokeWidth={2} />
            </TouchableOpacity>
          </View>
          <Button label="Reddet" variant="outline" disabled={busy} onPress={() => setRejecting(true)} />
          {hasPlan && <Text style={styles.hint}>Devam kipi: {modeLabel}</Text>}
        </>}
      </View>
    </View>}
    <BottomSheet visible={modeOpen} title="Devam kipi" onClose={() => setModeOpen(false)}>
      {PLAN_CONTINUE_MODES.map((option) => <SheetRow key={option.id} label={option.label} selected={option.id === mode}
        onPress={() => { setMode(option.id); setModeOpen(false); }} />)}
    </BottomSheet>
  </View>;
}

// Desktop :74 rounded-[10px] border-panel-border bg-surface-raised; :75 px-4 pt-3 11px medium text-text-dim;
// :83 px-4 py-2; :87 space-y-2 px-4 pb-3; :92 gap-2; :88/:111 11px text-text-dim; :91 12px text-error.
const styles = StyleSheet.create({
  card: { backgroundColor: colors.surfaceRaised, borderRadius: radius.lg, borderWidth: 1, borderColor: colors.panelBorder },
  head: { flexDirection: 'row', alignItems: 'center', paddingHorizontal: spacing.lg, paddingTop: spacing.md },
  headLabel: { color: colors.textDim, ...sans(typography.fontWeight.medium), fontSize: 11 },
  outcome: { marginLeft: 'auto', flexDirection: 'row', alignItems: 'center', gap: spacing.xs },
  plan: { maxHeight: PLAN_MAX_HEIGHT, paddingHorizontal: spacing.lg, paddingVertical: spacing.sm },
  missing: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.base },
  actions: { gap: spacing.sm, paddingHorizontal: spacing.lg, paddingBottom: spacing.md },
  hint: { color: colors.textDim, fontFamily: font.sans, fontSize: 11, lineHeight: 16 },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: 16 },
  note: {
    minHeight: 64, textAlignVertical: 'top', color: colors.foreground, backgroundColor: colors.pickerInput, borderWidth: 1,
    borderColor: colors.pickerBorder, borderRadius: radius.lg, paddingHorizontal: spacing.md, paddingVertical: spacing.md,
    fontFamily: font.sans, fontSize: typography.fontSize.base,
  },
  buttons: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', gap: spacing.sm },
  group: { flexDirection: 'row' },
  modeButton: { minHeight: 40, minWidth: 40, alignItems: 'center', justifyContent: 'center', borderWidth: 1, borderColor: colors.primary },
  groupStart: { borderTopRightRadius: 0, borderBottomRightRadius: 0 },
  groupEnd: { borderTopLeftRadius: 0, borderBottomLeftRadius: 0, borderLeftColor: colors.primaryForeground, borderTopRightRadius: radius.lg, borderBottomRightRadius: radius.lg },
  primary: { backgroundColor: colors.primary, borderColor: colors.primary },
  disabled: { opacity: 0.5 },
});
