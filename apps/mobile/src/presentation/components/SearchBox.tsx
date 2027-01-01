import { StyleSheet, TextInput, View } from 'react-native';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, typography } from '../theme.ts';
import { Icon } from './Icon.tsx';

export function SearchBox({ value, onChange, placeholder, autoFocus }: { value: string; onChange: (text: string) => void; placeholder: string; autoFocus?: boolean }) {
  return <View style={styles.box}>
    <Icon name={icons.search} size={20} color={colors.mutedForeground} />
    <TextInput selectionColor={colors.foreground} value={value} onChangeText={onChange} placeholder={placeholder} placeholderTextColor={colors.mutedForeground}
      accessibilityLabel={placeholder} autoFocus={autoFocus} autoCorrect={false} clearButtonMode="while-editing" returnKeyType="search" style={styles.input} />
  </View>;
}

const styles = StyleSheet.create({
  box: { height: 48, flexDirection: 'row', alignItems: 'center', gap: 10, backgroundColor: colors.surface, borderRadius: 24, paddingHorizontal: 16 },
  input: { flex: 1, height: 48, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, paddingVertical: 0 },
});
