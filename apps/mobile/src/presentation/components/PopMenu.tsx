import { useEffect, useRef, useState } from 'react';
import { Animated, Modal, Pressable, StyleSheet, Text, useWindowDimensions, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { font, sans } from '../font.ts';
import { colors, typography } from '../theme.ts';
import { Icon, type IconName } from './Icon.tsx';
import { lift, useStill } from './Motion.tsx';

export interface PopMenuItem { icon: IconName; label: string; danger?: boolean; disabled?: boolean; /** A line stands above it. */ apart?: boolean; onPress: () => void }

const GAP = 16;

/** A small menu beside the finger that held a row: under it, or above it near the bottom of the window. `side`: the
 *  edge of the window it hangs on. */
export function PopMenu({ visible, y, side = 'left', title, note, items, onClose }: { visible: boolean; y: number; side?: 'left' | 'right'; title?: string; note?: string; items: PopMenuItem[]; onClose: () => void }) {
  const insets = useSafeAreaInsets();
  const { height } = useWindowDimensions();
  const quiet = useStill();
  const [tall, setTall] = useState(0);
  const shown = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    if (!visible) return;
    shown.setValue(0);
    Animated.spring(shown, { toValue: 1, useNativeDriver: true, speed: quiet ? 100 : 22, bounciness: quiet ? 0 : 6 }).start();
  }, [visible]);
  const below = y + GAP + tall <= height - insets.bottom - GAP;
  const top = below ? y + GAP : Math.max(insets.top + GAP, y - GAP - tall);
  return <Modal visible={visible} transparent animationType="fade" onRequestClose={onClose} statusBarTranslucent>
    <Pressable accessibilityRole="button" accessibilityLabel="Kapat" style={[StyleSheet.absoluteFill, styles.dark]} onPress={onClose} />
    <Animated.View accessibilityViewIsModal onLayout={(event) => setTall(event.nativeEvent.layout.height)}
      style={[styles.menu, styles[side], lift, { top, opacity: tall === 0 ? 0 : shown, transform: [{ scale: shown.interpolate({ inputRange: [0, 1], outputRange: [0.92, 1] }) }] }]}>
      {title && <Text numberOfLines={1} style={styles.title}>{title}</Text>}
      {items.map((item) => <Pressable key={item.label} accessibilityRole="button" accessibilityState={{ disabled: item.disabled }} disabled={item.disabled}
        style={({ pressed }) => [styles.row, item.apart && styles.apart, (pressed || item.disabled) && styles.off]} onPress={item.onPress}>
        <Icon name={item.icon} size={22} color={item.danger ? colors.destructive : colors.foreground} />
        <Text style={[styles.label, item.danger && styles.danger]}>{item.label}</Text>
      </Pressable>)}
      {note && <View style={styles.noteBox}><Text style={styles.note}>{note}</Text></View>}
    </Animated.View>
  </Modal>;
}

const styles = StyleSheet.create({
  dark: { backgroundColor: colors.scrim },
  menu: { position: 'absolute', width: 260, borderRadius: 26, backgroundColor: colors.card, paddingHorizontal: 20, paddingVertical: 10 },
  left: { left: 22 },
  right: { right: 16, width: 312 },
  apart: { borderTopWidth: StyleSheet.hairlineWidth, borderTopColor: colors.border },
  title: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, paddingVertical: 6 },
  row: { minHeight: 48, flexDirection: 'row', alignItems: 'center', gap: 14 },
  off: { opacity: 0.45 },
  label: { flex: 1, color: colors.foreground, ...sans('500'), fontSize: typography.fontSize.base, lineHeight: typography.lineHeight.base },
  danger: { color: colors.destructive },
  noteBox: { paddingVertical: 6 },
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
});
