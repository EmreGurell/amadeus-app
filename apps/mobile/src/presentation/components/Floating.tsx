import { GlassView, isLiquidGlassAvailable } from 'expo-glass-effect';
import type { ReactNode } from 'react';
import { Platform, StyleSheet, View } from 'react-native';
import { colors } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';
import { lift, Press } from './Motion.tsx';

const glass = Platform.OS === 'ios' && isLiquidGlassAvailable();

export interface HeaderAction { icon: IconName; label: string; onPress: () => void }

/** One or more round buttons on a pane that floats over the page: glass where the system has it. */
export function Floating({ children }: { children: ReactNode }) {
  return glass ? <GlassView isInteractive glassEffectStyle="regular" style={styles.pane}>{children}</GlassView>
    : <View style={[styles.pane, styles.solid, lift]}>{children}</View>;
}

export function FloatingButtons({ actions }: { actions: HeaderAction[] }) {
  return <Floating>{actions.map((action) => <Press key={action.label} label={action.label} onPress={action.onPress} style={styles.button}>
    <Icon name={action.icon} size={24} color={colors.foreground} />
  </Press>)}</Floating>;
}

const styles = StyleSheet.create({
  pane: { height: 46, minWidth: 46, borderRadius: 23, flexDirection: 'row', alignItems: 'center', justifyContent: 'center' },
  solid: { backgroundColor: colors.card, borderWidth: StyleSheet.hairlineWidth, borderColor: colors.border },
  button: { width: 46, height: 46, alignItems: 'center', justifyContent: 'center' },
});
