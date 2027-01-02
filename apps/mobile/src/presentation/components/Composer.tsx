import { StyleSheet, Text, TextInput, useColorScheme, View } from 'react-native';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, typography, tokenHex } from '../theme.ts';
import type { AgentAvatarModel } from '../agent-avatar-model.ts';
import { AgentAvatar } from './AgentAvatar.tsx';
import { Icon } from './Icon.tsx';
import { Beam, Press } from './Motion.tsx';
import { ProviderLogo } from './ProviderLogo.tsx';

const MAX_INPUT_HEIGHT = 140;

export interface ComposerModel { name: string; brand?: string; /** The bot's face; without one the provider's mark. */ avatar?: AgentAvatarModel | null; effort?: string; onPress?: () => void }

// The message box (Penpot 2.1): the text above, its tools below; a light circles it while a turn runs.
export function Composer({ value, onChangeText, onSubmit, onStop, onPlus, plusOpen = false, model, planMode = false, onPlanOff, sendBlocked = false, streaming = false, disabled = false, placeholder = 'Mesaj yaz' }: {
  value: string;
  onChangeText: (text: string) => void;
  onSubmit: () => void;
  // While a turn runs an empty draft shows a stop button; a typed draft still sends (queued behind the turn).
  onStop?: () => void;
  // Shows the "+" that opens the menu (files, skills, plan mode).
  onPlus?: () => void;
  plusOpen?: boolean;
  // Who answers; without `onPress` it can no longer be changed.
  model?: ComposerModel;
  // Plan mode is on: the chip says so and a touch turns it off.
  planMode?: boolean;
  onPlanOff?: () => void;
  // A file is still uploading: the message waits for it.
  sendBlocked?: boolean;
  streaming?: boolean;
  disabled?: boolean;
  placeholder?: string;
}) {
  const stopping = streaming && onStop !== undefined && value.trim().length === 0;
  const blocked = !stopping && (disabled || sendBlocked || value.trim().length === 0);
  const label = model && <>
    {model.avatar ? <AgentAvatar avatar={model.avatar} size={24} shape="circle" /> : model.brand ? <ProviderLogo brand={model.brand} size={18} plain /> : null}
    <Text numberOfLines={1} style={styles.modelName}>{model.name}</Text>
    {model.effort ? <Text numberOfLines={1} style={styles.effort}>{model.effort}</Text> : null}
  </>;
  // A field of several lines ignores a colour that changes with the theme and draws the system's blue caret.
  const ink = tokenHex('foreground', useColorScheme() === 'light' ? 'light' : 'dark');
  return <Beam on={streaming}>
    <View style={styles.box}>
      <TextInput selectionColor={ink}
        multiline editable={!disabled} value={value} onChangeText={onChangeText} placeholder={placeholder}
        placeholderTextColor={colors.mutedForeground} style={styles.input} accessibilityLabel={placeholder}
      />
      <View style={styles.row}>
        {onPlus && <Press label="Ekle" state={{ expanded: plusOpen }} disabled={disabled} onPress={onPlus} style={styles.round}><Icon name="Plus" size={24} color={colors.foreground} /></Press>}
        {planMode && onPlanOff && <Press label="Plan modunu kapat" onPress={onPlanOff} style={styles.plan}>
          <Icon name="ListChecks" size={18} color={colors.foreground} /><Text style={styles.planText}>Plan</Text>
        </Press>}
        <View style={styles.model}>
          {model?.onPress ? <Press label={`Model: ${[model.name, model.effort].filter(Boolean).join(', ')}`} onPress={model.onPress} style={styles.modelPress}>{label}</Press>
            : model && <View style={styles.modelPress}>{label}</View>}
        </View>
        <Press label={stopping ? 'Durdur' : 'Gönder'} disabled={blocked} onPress={stopping ? onStop : onSubmit} style={[styles.round, blocked ? styles.sendRest : styles.send]}>
          <Icon name={stopping ? icons.stop : icons.send} size={22} color={blocked ? colors.mutedForeground : colors.primaryForeground} />
        </Press>
      </View>
    </View>
  </Beam>;
}

const styles = StyleSheet.create({
  box: { paddingTop: 14, paddingBottom: 9, paddingLeft: 17, paddingRight: 9 },
  input: { maxHeight: MAX_INPUT_HEIGHT, minHeight: 26, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: 24, padding: 0, paddingTop: 0, paddingBottom: 0, paddingRight: 8 },
  row: { flexDirection: 'row', alignItems: 'center', marginTop: 11, marginLeft: -8 },
  round: { width: 40, height: 40, borderRadius: 20, alignItems: 'center', justifyContent: 'center' },
  send: { backgroundColor: colors.primary },
  sendRest: { backgroundColor: colors.pickerSelected },
  plan: { height: 34, borderRadius: 17, flexDirection: 'row', alignItems: 'center', gap: 6, paddingHorizontal: 12, backgroundColor: colors.pickerSelected },
  planText: { color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.sm },
  model: { flex: 1, minWidth: 0, flexDirection: 'row' },
  modelPress: { flexShrink: 1, flexDirection: 'row', alignItems: 'center', gap: 6, minHeight: 40, paddingHorizontal: 10 },
  modelName: { flexShrink: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
  effort: { flexShrink: 0, color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm },
});
