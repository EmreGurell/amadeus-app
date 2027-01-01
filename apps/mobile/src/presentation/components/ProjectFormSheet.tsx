import { useEffect, useState } from 'react';
import { StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { colors, spacing, typography } from '../theme.ts';
import { BottomSheet } from './BottomSheet.tsx';
import { Button } from './Button.tsx';
import { Field } from './Field.tsx';

export interface ProjectFormValues { name: string; instructions: string }

// Name and instructions of a project, for creating one or editing an existing one.
export function ProjectFormSheet({ visible, title, submitLabel, initial, onClose, onSubmit }: {
  visible: boolean;
  title: string;
  submitLabel: string;
  initial: ProjectFormValues;
  onClose: () => void;
  onSubmit: (values: ProjectFormValues) => Promise<void>;
}) {
  const [values, setValues] = useState(initial);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  useEffect(() => { if (visible) { setValues(initial); setError(''); } }, [visible]);
  const canSubmit = values.name.trim() !== '' && !busy;
  const submit = async () => {
    setBusy(true);
    setError('');
    try { await onSubmit({ name: values.name.trim(), instructions: values.instructions }); }
    catch (failure) { setError(failure instanceof Error && failure.message ? failure.message : 'Kaydedilemedi.'); }
    finally { setBusy(false); }
  };
  return <BottomSheet visible={visible} title={title} onClose={onClose}>
    <View style={styles.form}>
      <Field label="Ad" value={values.name} onChangeText={(name) => setValues({ ...values, name })} maxLength={80} />
      <Field label="Talimat" value={values.instructions} onChangeText={(instructions) => setValues({ ...values, instructions })}
        multiline style={styles.instructions} textAlignVertical="top" placeholder="Botların bu projede bilmesi gerekenler" />
      {error !== '' && <Text style={styles.error}>{error}</Text>}
      <Button label={busy ? 'Kaydediliyor' : submitLabel} disabled={!canSubmit} onPress={() => void submit()} />
    </View>
  </BottomSheet>;
}

const styles = StyleSheet.create({
  form: { gap: 18, paddingBottom: spacing.sm },
  instructions: { minHeight: 120, maxHeight: 220 },
  error: { color: colors.errorSoft, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
