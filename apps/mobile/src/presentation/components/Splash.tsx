import { useEffect, useRef, useState } from 'react';
import { AccessibilityInfo, Animated, Easing, StyleSheet } from 'react-native';
import { colors } from '../theme.ts';
import { Mark } from './Mark.tsx';

/** The mark glints twice while the app opens (desktop splash), then makes way. It never takes a touch. */
export function Splash() {
  const [gone, setGone] = useState(false);
  const glint = useRef(new Animated.Value(1)).current;
  const out = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    let run: Animated.CompositeAnimation | undefined;
    let left = false;
    const dip = (to: number) => Animated.timing(glint, { toValue: to, duration: 200, easing: Easing.inOut(Easing.quad), useNativeDriver: true });
    const start = (still: boolean) => {
      if (left) return;
      run = Animated.sequence([...(still ? [Animated.delay(200)] : [Animated.delay(120), dip(0.55), dip(1), dip(0.55), dip(1)]),
        Animated.timing(out, { toValue: 1, duration: 280, easing: Easing.in(Easing.cubic), useNativeDriver: true })]);
      run.start(({ finished }) => { if (finished) setGone(true); });
    };
    AccessibilityInfo.isReduceMotionEnabled().then(start, () => start(true));
    return () => { left = true; run?.stop(); };
  }, [glint, out]);
  if (gone) return null;
  return <Animated.View pointerEvents="none" accessibilityElementsHidden importantForAccessibility="no-hide-descendants"
    style={[styles.page, { opacity: out.interpolate({ inputRange: [0, 1], outputRange: [1, 0] }) }]}>
    <Animated.View style={{ opacity: glint, transform: [{ scale: out.interpolate({ inputRange: [0, 1], outputRange: [1, 1.18] }) }] }}><Mark size={132} bare /></Animated.View>
  </Animated.View>;
}

const styles = StyleSheet.create({
  page: { ...StyleSheet.absoluteFillObject, alignItems: 'center', justifyContent: 'center', backgroundColor: colors.background },
});
