import { useState } from 'react';
import { ScrollView, StyleSheet, Text, TextInput, View } from 'react-native';
import { isPendingReview, type Task } from '../../domain/entities.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { font, sans } from '../font.ts';
import { taskStatusColor, taskStatusLabel } from '../format.ts';
import { icons } from '../navigation.ts';
import { Button } from './Button.tsx';
import { IconButton } from './IconButton.tsx';

// Modelled after the retired Electron TaskReview.tsx (removed 2026-11-09,
// see git history): a "paused" task whose error_message
// starts with "verification_pending:" is the agent's own done claim, not a
// verified fact - a human reads the output and accepts or rejects it here
// before the task is allowed to become done|error for real.
export function TaskDetail({ task, loading, error, agentName, onBack, onRefresh, onReview, reviewBusy, reviewError }: {
  task: Task | null; loading: boolean; error: string; agentName?: string;
  onBack: () => void; onRefresh: () => void;
  onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  reviewBusy: boolean; reviewError: string;
}) {
  return <View style={styles.container}>
    <View style={styles.topRow}>
      <IconButton icon={icons.back} label="Geri" onPress={onBack} />
      <IconButton icon={icons.refresh} label="Yenile" variant="plain" onPress={onRefresh} />
    </View>
    {error !== '' && <Text style={styles.error}>{error}</Text>}
    {loading && !task && <Text style={styles.empty}>Yükleniyor…</Text>}
    {task && <TaskBody task={task} agentName={agentName} onReview={onReview} reviewBusy={reviewBusy} reviewError={reviewError} />}
  </View>;
}

function TaskBody({ task, agentName, onReview, reviewBusy, reviewError }: {
  task: Task; agentName?: string;
  onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  reviewBusy: boolean; reviewError: string;
}) {
  const pendingReview = isPendingReview(task);
  return <ScrollView contentContainerStyle={styles.body}>
    <Text style={styles.eyebrow}>TSK-{String(task.id).padStart(3, '0')}</Text>
    <View style={styles.statusRow}>
      <View style={[styles.statusDot, { backgroundColor: taskStatusColor(task.status) }]} />
      <Text style={styles.statusText}>{pendingReview ? 'İnceleme bekliyor' : taskStatusLabel(task.status)}</Text>
      {agentName && <Text style={styles.agent}>· {agentName}</Text>}
    </View>
    <Text style={styles.section}>İstek</Text>
    <Text style={styles.prompt}>{task.prompt}</Text>
    {pendingReview
      ? <ReviewForm task={task} onReview={onReview} busy={reviewBusy} error={reviewError} />
      : <ResultView task={task} />}
  </ScrollView>;
}

function ResultView({ task }: { task: Task }) {
  const note = task.errorMessage
    ?.replace(/^verification_accepted:/, 'Kabul notu:')
    .replace(/^verification_rejected:/, 'Ret gerekçesi:')
    .replace(/^cancelled:/, 'İptal notu:');
  return <>
    <Text style={styles.section}>Sonuç</Text>
    <Text style={styles.output}>{task.output || 'Kayıtlı çıktı yok.'}</Text>
    {note && <Text style={styles.note}>{note}</Text>}
  </>;
}

function ReviewForm({ task, onReview, busy, error }: {
  task: Task; onReview: (accepted: boolean, evidence: string) => Promise<boolean>;
  busy: boolean; error: string;
}) {
  const [evidence, setEvidence] = useState('');
  const disabled = busy || evidence.trim().length === 0;
  return <>
    <Text style={styles.section}>Sonuç</Text>
    <Text style={styles.help}>Bu çıktı ajanın beyanıdır. Değişikliği ve test sonucunu ayrıca kontrol edin.</Text>
    <Text style={styles.output}>{task.output || 'Çıktı yok'}</Text>
    <Text style={styles.label}>Kontrol kanıtı veya ret gerekçesi</Text>
    <TextInput selectionColor={colors.foreground}
      style={styles.input}
      value={evidence}
      onChangeText={setEvidence}
      editable={!busy}
      multiline
      placeholder="Ne kontrol ettiğinizi yazın…"
      placeholderTextColor={colors.placeholder}
    />
    {error !== '' && <Text style={styles.error}>{error}</Text>}
    <View style={styles.reviewRow}>
      <Button label="İnceledim, kabul et" style={styles.button} disabled={disabled} onPress={() => void onReview(true, evidence)} />
      <Button label="Reddet" variant="destructive" style={styles.button} disabled={disabled} onPress={() => void onReview(false, evidence)} />
    </View>
  </>;
}

const styles = StyleSheet.create({
  container: { flex: 1, gap: spacing.lg },
  topRow: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  empty: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base },
  error: { color: colors.error, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  body: { backgroundColor: colors.card, borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.lg, gap: spacing.md, paddingBottom: spacing['2xl'] },
  eyebrow: { color: colors.mutedForeground, fontFamily: font.mono, fontSize: typography.fontSize.sm },
  statusRow: { flexDirection: 'row', alignItems: 'center', flexWrap: 'wrap', gap: spacing.sm },
  statusDot: { width: spacing.sm, height: spacing.sm, borderRadius: spacing.sm / 2 },
  statusText: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  agent: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  section: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm, marginTop: spacing.sm },
  prompt: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  help: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.base },
  output: {
    color: colors.foreground, fontFamily: font.mono, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.base,
    backgroundColor: colors.pickerInput, borderWidth: 1, borderColor: colors.pickerBorder, borderRadius: radius.lg, padding: spacing.md,
  },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  label: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, marginTop: spacing.xs },
  input: {
    color: colors.foreground, backgroundColor: colors.pickerInput, borderWidth: 1,
    borderColor: colors.pickerBorder, borderRadius: radius.lg, padding: spacing.md, fontFamily: font.sans,
    fontSize: typography.fontSize.base, minHeight: typography.lineHeight.base * 4, textAlignVertical: 'top',
  },
  reviewRow: { flexDirection: 'row', gap: spacing.md, marginTop: spacing.xs },
  button: { flex: 1 },
});
