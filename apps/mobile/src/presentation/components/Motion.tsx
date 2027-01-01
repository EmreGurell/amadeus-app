import * as Haptics from 'expo-haptics';
import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from 'react';
import { AccessibilityInfo, Animated, Easing, Image, Pressable, StyleSheet, View, type AccessibilityState, type StyleProp, type ViewStyle } from 'react-native';
import { font } from '../font.ts';
import { colors, typography } from '../theme.ts';

// The desktop's movements on the phone. Everything here stands still while the system asks for less motion.

let still = true; // until the system has answered
const watchers = new Set<() => void>();
const setStill = (next: boolean) => { if (next !== still) { still = next; for (const tell of watchers) tell(); } };
let asked = false;
function watchStill(tell: () => void) {
  if (!asked) {
    asked = true;
    AccessibilityInfo.addEventListener('reduceMotionChanged', setStill);
    AccessibilityInfo.isReduceMotionEnabled().then(setStill, () => setStill(false));
  }
  watchers.add(tell);
  return () => { watchers.delete(tell); };
}
export const useStill = (): boolean => useSyncExternalStore(watchStill, () => still);

export const tick = (): void => { void Haptics.selectionAsync().catch(() => {}); };

/** A turn of `ms`, over and over while `on`. */
function useLoop(on: boolean, ms: number): Animated.Value {
  const quiet = useStill();
  const turn = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    if (!on || quiet) return undefined;
    turn.setValue(0);
    const run = Animated.loop(Animated.timing(turn, { toValue: 1, duration: ms, easing: Easing.linear, useNativeDriver: true, isInteraction: false }));
    run.start();
    return () => run.stop();
  }, [on, quiet, ms, turn]);
  return turn;
}

/** A button that gives a little under the finger and ticks. */
export function Press({ label, onPress, children, style, disabled = false, state, hint }: {
  label: string; onPress: () => void; children: ReactNode; style?: StyleProp<ViewStyle>; disabled?: boolean; state?: AccessibilityState; hint?: string;
}) {
  const scale = useRef(new Animated.Value(1)).current;
  const to = (value: number) => Animated.spring(scale, { toValue: value, useNativeDriver: true, speed: 40, bounciness: value === 1 ? 9 : 0 }).start();
  return <Pressable accessibilityRole="button" accessibilityLabel={label} accessibilityHint={hint} accessibilityState={{ disabled, ...state }} hitSlop={4} disabled={disabled}
    onPressIn={() => to(0.93)} onPressOut={() => to(1)} onPress={() => { tick(); onPress(); }}>
    <Animated.View style={[style, { transform: [{ scale }] }]}>{children}</Animated.View>
  </Pressable>;
}

/** Comes up softly once (desktop fade-up). */
export function Rise({ children, delay = 0, style }: { children: ReactNode; delay?: number; style?: StyleProp<ViewStyle> }) {
  const quiet = useStill();
  const shown = useRef(new Animated.Value(quiet ? 1 : 0)).current;
  useEffect(() => {
    Animated.timing(shown, { toValue: 1, duration: 380, delay, easing: Easing.out(Easing.cubic), useNativeDriver: true, isInteraction: false }).start();
  }, [delay, shown]);
  return <Animated.View style={[style, { opacity: shown, transform: [{ translateY: shown.interpolate({ inputRange: [0, 1], outputRange: [12, 0] }) }] }]}>{children}</Animated.View>;
}

const SHINE_LETTERS = 60;

/** A light passes over the words while something runs (desktop bui-shine). */
export function Shine({ text }: { text: string }) {
  const quiet = useStill();
  const pass = useLoop(true, 1900);
  const letters = [...text].slice(0, SHINE_LETTERS);
  return <View accessible accessibilityLabel={text} style={styles.shine}>{letters.map((letter, index) => {
    const at = 0.12 + (index / letters.length) * 0.66;
    return <Animated.Text key={index} style={[styles.letter, { opacity: quiet ? 0.6 : pass.interpolate({ inputRange: [0, at - 0.11, at, at + 0.11, 1], outputRange: [0.45, 0.45, 1, 0.45, 0.45] }) }]}>{letter}</Animated.Text>;
  })}</View>;
}

/** The light that circles the message box while a bot works (desktop composer-beam.css, 1.96 s a lap). */
export function Beam({ on, children }: { on: boolean; children: ReactNode }) {
  const [width, setWidth] = useState(0);
  const turn = useLoop(on, 1960);
  const shown = useRef(new Animated.Value(0)).current;
  useEffect(() => { Animated.timing(shown, { toValue: on ? 1 : 0, duration: on ? 600 : 500, useNativeDriver: true, isInteraction: false }).start(); }, [on, shown]);
  const side = width * 1.42;
  return <View style={[styles.beam, lift]}>
    <View onLayout={(event) => setWidth(event.nativeEvent.layout.width)} style={styles.beamEdge}>
      <View pointerEvents="none" style={styles.beamLight}>
        <AnimatedImage source={require('../../../assets/deneme/isik.png')} tintColor={colors.foreground}
          style={{ width: side, height: side, opacity: shown, transform: [{ rotate: turn.interpolate({ inputRange: [0, 1], outputRange: ['0deg', '360deg'] }) }] }} />
      </View>
      <View style={styles.beamInside}>{children}</View>
    </View>
  </View>;
}
const AnimatedImage = Animated.createAnimatedComponent(Image);

/** What floats over the page. */
export const lift: ViewStyle = { shadowColor: '#000000', shadowOpacity: 0.08, shadowRadius: 12, shadowOffset: { width: 0, height: 5 }, elevation: 3 };

const styles = StyleSheet.create({
  shine: { flexShrink: 1, flexDirection: 'row', overflow: 'hidden' },
  letter: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  beam: { borderRadius: 28, backgroundColor: colors.composerSurface },
  beamEdge: { borderRadius: 28, overflow: 'hidden', backgroundColor: colors.border, padding: 1.25 },
  beamLight: { ...StyleSheet.absoluteFillObject, alignItems: 'center', justifyContent: 'center' },
  beamInside: { borderRadius: 26.75, backgroundColor: colors.composerSurface },
});
