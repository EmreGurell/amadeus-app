import { useState } from 'react';
import { ScrollView, StyleSheet, Text, View } from 'react-native';
import { isPendingReview, type Task } from '../../domain/entities.ts';
import { colors, spacing, typography } from '../theme.ts';
import { font } from '../font.ts';
import { taskStatusLabel } from '../format.ts';
import { icons } from '../navigation.ts';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';
import { ScreenHeader } from './ScreenHeader.tsx';
import { Section } from './Section.tsx';

// Modelled after the retired Electron TaskReview.tsx (removed 2026-11-09,
// see git history): a "paused" task whose error_message
// starts with "verification_pending:" is the agent's own done claim, not a
// verified fact - a human reads the output and accepts or rejects it here
// before the task is allowed to become done|error for real.
export function TaskDetail({ task, loading, error, agentName, onRefresh, onReview, reviewBusy, reviewError }: {
  task: Task | null; loading: boolean; error: string; agentName?: string;
  onRefresh: () => void;
  onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  reviewBusy: boolean; reviewError: string;
}) {
  const status = task ? [agentName, isPendingReview(task) ? 'incelemeni bekliyor' : taskStatusLabel(task.status)].filter(Boolean).join(', ') : undefined;
  return <View style={styles.container}>
    <ScreenHeader title={task ? `İş ${task.id}` : 'İş'} subtitle={status} back="/ajanlar" actions={[{ icon: icons.refresh, label: 'Yenile', onPress: onRefresh }]} />
    {error !== '' && <Text style={styles.error}>{error}</Text>}
    {loading && !task && <Text style={styles.help}>Yükleniyor</Text>}
    {task && <TaskBody task={task} onReview={onReview} reviewBusy={reviewBusy} reviewError={reviewError} />}
  </View>;
}

function TaskBody({ task, onReview, reviewBusy, reviewError }: {
  task: Task; onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  reviewBusy: boolean; reviewError: string;
}) {
  return <ScrollView automaticallyAdjustKeyboardInsets keyboardShouldPersistTaps="handled" contentContainerStyle={styles.body} style={styles.list}>
    <Section title="İstek"><Text selectable style={styles.prompt}>{task.prompt}</Text></Section>
    {isPendingReview(task)
      ? <ReviewForm task={task} onReview={onReview} busy={reviewBusy} error={reviewError} />
      : <ResultView task={task} />}
  </ScrollView>;
}

function ResultView({ task }: { task: Task }) {
  const note = task.errorMessage
    ?.replace(/^verification_accepted:/, 'Kabul notu:')
    .replace(/^verification_rejected:/, 'Ret gerekçesi:')
    .replace(/^cancelled:/, 'İptal notu:');
  return <Section title="Sonuç">
    <Text selectable style={styles.prompt}>{task.output || 'Kayıtlı çıktı yok.'}</Text>
    {note && <Text style={styles.help}>{note}</Text>}
  </Section>;
}

function ReviewForm({ task, onReview, busy, error }: {
  task: Task; onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  busy: boolean; error: string;
}) {
  const [evidence, setEvidence] = useState('');
  const disabled = busy || evidence.trim().length === 0;
  return <>
    <Section title="Sonuç">
      <Text selectable style={styles.prompt}>{task.output || 'Çıktı yok'}</Text>
      <Text style={styles.help}>Bu, botun kendi beyanı. Değişikliği ayrıca kontrol et.</Text>
    </Section>
    <View style={styles.form}>
      <Field label="Notun" value={evidence} onChangeText={setEvidence} editable={!busy} multiline textAlignVertical="top" style={styles.input}
        placeholder="Neyi kontrol ettin ya da neden reddediyorsun?" />
      {error !== '' && <Text style={styles.error}>{error}</Text>}
      <View style={styles.reviewRow}>
        <Button label="Reddet" variant="outline" style={styles.deny} disabled={disabled} onPress={() => void onReview(false, evidence)} />
        <Button label="İnceledim, kabul et" style={styles.accept} disabled={disabled} onPress={() => void onReview(true, evidence)} />
      </View>
    </View>
  </>;
}

const styles = StyleSheet.create({
  container: { flex: 1, gap: spacing.lg },
  list: { marginTop: -spacing.lg },
  body: { paddingBottom: spacing['3xl'] },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  prompt: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  help: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, marginTop: spacing.sm },
  form: { gap: spacing.lg, marginTop: 20 },
  input: { minHeight: 96 },
  reviewRow: { flexDirection: 'row', gap: 10 },
  deny: { flex: 1 },
  accept: { flex: 1.7 },
});
