import { useEffect, useRef } from 'react';
import { Animated, BackHandler, Pressable, StyleSheet, Text, View } from 'react-native';
import { font } from '../font.ts';
import { colors, typography } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';
import { Toggle } from './Toggle.tsx';
import { lift, tick, useStill } from './Motion.tsx';

/** What "+" offers (Penpot 2.3). It lies over the chat, not in a window of its own: the system's photo and file pickers
 *  cannot open while one is closing. */
export function PlusMenu({ bottom, onClose, onPhoto, onFile, onSkills, plan, approval }: {
  bottom: number; onClose: () => void; onPhoto: () => void; onFile: () => void; onSkills?: () => void;
  plan?: { on: boolean; onChange: (on: boolean) => void };
  approval: { label: string; onPress: () => void };
}) {
  const quiet = useStill();
  const shown = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    Animated.spring(shown, { toValue: 1, useNativeDriver: true, speed: quiet ? 100 : 22, bounciness: quiet ? 0 : 6 }).start();
    const back = BackHandler.addEventListener('hardwareBackPress', () => { onClose(); return true; });
    return () => back.remove();
  }, []);
  const item = (icon: IconName, label: string, run: () => void) => <Pressable accessibilityRole="button" accessibilityLabel={label} style={styles.row} onPress={() => { tick(); onClose(); run(); }}>
    <Icon name={icon} size={24} color={colors.foreground} /><Text style={styles.label}>{label}</Text>
  </Pressable>;
  return <View accessibilityViewIsModal style={StyleSheet.absoluteFill}>
    <Animated.View style={[StyleSheet.absoluteFill, styles.dark, { opacity: shown }]} />
    <Pressable accessibilityRole="button" accessibilityLabel="Kapat" style={StyleSheet.absoluteFill} onPress={onClose} />
    <Animated.View style={[styles.menu, lift, { bottom, opacity: shown, transform: [{ translateY: shown.interpolate({ inputRange: [0, 1], outputRange: [18, 0] }) }, { scale: shown.interpolate({ inputRange: [0, 1], outputRange: [0.94, 1] }) }] }]}>
      {item('Image', 'Fotoğraf', onPhoto)}
      {item('FileText', 'Dosya', onFile)}
      {onSkills && item('Wrench', 'Beceriler', onSkills)}
      <View style={styles.line} />
      {plan && <View style={styles.row}>
        <Icon name="ListChecks" size={24} color={colors.foreground} /><Text style={styles.label}>Plan modu</Text>
        <Toggle style={styles.toggle} label="Plan modu" value={plan.on} onChange={(on) => { tick(); plan.onChange(on); }} />
      </View>}
      <Pressable accessibilityRole="button" accessibilityLabel={`Onay modu, ${approval.label}`} style={styles.row} onPress={() => { tick(); onClose(); approval.onPress(); }}>
        <Icon name="ShieldCheck" size={24} color={colors.foreground} />
        <View style={styles.fill}><Text style={styles.label}>Onay modu</Text><Text style={styles.detail}>{approval.label}</Text></View>
        <Icon name="ChevronRight" size={18} color={colors.mutedForeground} />
      </Pressable>
    </Animated.View>
  </View>;
}

const styles = StyleSheet.create({
  dark: { backgroundColor: colors.scrim },
  menu: { position: 'absolute', left: 12, width: 272, borderRadius: 28, backgroundColor: colors.card, paddingHorizontal: 20, paddingVertical: 8 },
  row: { minHeight: 52, flexDirection: 'row', alignItems: 'center', gap: 14, paddingVertical: 6 },
  fill: { flex: 1 },
  toggle: { alignSelf: 'center' },
  label: { flex: 1, color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  detail: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  line: { height: StyleSheet.hairlineWidth, backgroundColor: colors.input, marginVertical: 4 },
});
