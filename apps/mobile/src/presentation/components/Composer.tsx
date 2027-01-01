import { StyleSheet, TextInput, View } from 'react-native';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { IconButton } from './IconButton.tsx';

const SEND_SIZE = 36;
const MAX_INPUT_HEIGHT = 120;

// Pill input with a round send button, like the ChatGPT iOS composer.
export function Composer({ value, onChangeText, onSubmit, onStop, onAttach, planMode = false, onPlanMode, sendBlocked = false, streaming = false, disabled = false, placeholder = 'Mesaj yaz' }: {
  value: string;
  onChangeText: (text: string) => void;
  onSubmit: () => void;
  // While a turn runs an empty draft shows a stop button; a typed draft still sends (queued behind the turn).
  onStop?: () => void;
  // Shows the "+" that opens the file picker.
  onAttach?: () => void;
  // The "Plan modu" switch; passed only where plan mode exists (a Claude target).
  planMode?: boolean;
  onPlanMode?: (on: boolean) => void;
  // A file is still uploading: the message waits for it.
  sendBlocked?: boolean;
  streaming?: boolean;
  disabled?: boolean;
  placeholder?: string;
}) {
  const stopping = streaming && onStop !== undefined && value.trim().length === 0;
  return <View style={styles.pill}>
    {onAttach && <IconButton icon="Plus" label="Dosya ekle" variant="plain" size={SEND_SIZE} disabled={disabled} onPress={onAttach} />}
    {onPlanMode && <IconButton icon="ListChecks" strokeWidth={2} label="Plan modu" variant="plain" size={SEND_SIZE} active={planMode} disabled={disabled}
      onPress={() => onPlanMode(!planMode)} />}
    <TextInput selectionColor={colors.foreground}
      multiline editable={!disabled} value={value} onChangeText={onChangeText} placeholder={placeholder}
      placeholderTextColor={colors.placeholder} style={styles.input} accessibilityLabel={placeholder}
    />
    {stopping
      ? <IconButton icon={icons.stop} label="Durdur" variant="primary" shape="circle" size={SEND_SIZE} onPress={onStop} />
      : <IconButton icon={icons.send} label="Gönder" variant="primary" shape="circle" size={SEND_SIZE}
        disabled={disabled || sendBlocked || value.trim().length === 0} onPress={onSubmit} />}
  </View>;
}

const styles = StyleSheet.create({
  pill: {
    flexDirection: 'row', alignItems: 'flex-end', gap: spacing.sm, backgroundColor: colors.composerSurface, borderWidth: 1, borderColor: colors.border,
    borderRadius: radius['2xl'] + spacing.sm, paddingLeft: spacing.sm, paddingRight: spacing.sm, paddingVertical: spacing.sm,
  },
  input: {
    flex: 1, maxHeight: MAX_INPUT_HEIGHT, color: colors.foreground, fontFamily: font.sans,
    fontSize: typography.fontSize.md, paddingTop: spacing.sm, paddingBottom: spacing.sm,
  },
});
