import { useEffect, useRef } from 'react';
import { Animated, Pressable, StyleSheet, type StyleProp, type ViewStyle } from 'react-native';
import { colors } from '../theme.ts';

const TRAVEL = 20;

/** An on/off switch in the app's own two tones: the system's ignores the knob's colour, and a white knob on a white
 *  track cannot be seen in the dark theme. */
export function Toggle({ label, value, onChange, disabled = false, style }: { label: string; value: boolean; onChange: (on: boolean) => void; disabled?: boolean; style?: StyleProp<ViewStyle> }) {
  const at = useRef(new Animated.Value(value ? 1 : 0)).current;
  useEffect(() => { Animated.timing(at, { toValue: value ? 1 : 0, duration: 160, useNativeDriver: true }).start(); }, [at, value]);
  return <Pressable accessibilityRole="switch" accessibilityLabel={label} accessibilityState={{ checked: value, disabled }} disabled={disabled} hitSlop={8}
    onPress={() => onChange(!value)} style={[styles.track, { backgroundColor: value ? colors.primary : colors.pickerSelected }, disabled && styles.disabled, style]}>
    <Animated.View style={[styles.knob, { backgroundColor: value ? colors.background : colors.foreground,
      transform: [{ translateX: at.interpolate({ inputRange: [0, 1], outputRange: [0, TRAVEL] }) }] }]} />
  </Pressable>;
}

const styles = StyleSheet.create({
  track: { width: 50, height: 30, borderRadius: 15, padding: 3 },
  knob: { width: 24, height: 24, borderRadius: 12 },
  disabled: { opacity: 0.5 },
});
