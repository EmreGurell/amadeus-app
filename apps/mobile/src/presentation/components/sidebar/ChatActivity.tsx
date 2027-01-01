import { useEffect, useRef, useState } from 'react';
import { AccessibilityInfo, Animated, Easing, StyleSheet, Text, View } from 'react-native';
import { describeSessionActivity, type SessionActivity, type SessionActivityCounts } from '../../../application/chat-activity.ts';
import { sans } from '../../font.ts';
import { colors, faded } from '../../theme.ts';

export function useActivityMotion(status: SessionActivity) {
  // Stay still until the platform preference is known.
  const [reduceMotion, setReduceMotion] = useState(true);
  const progress = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    let mounted = true;
    let changed = false;
    const subscription = AccessibilityInfo.addEventListener('reduceMotionChanged', (enabled) => {
      changed = true;
      setReduceMotion(enabled);
    });
    AccessibilityInfo.isReduceMotionEnabled().then((enabled) => {
      if (mounted && !changed) setReduceMotion(enabled);
    }).catch(() => {});
    return () => { mounted = false; subscription.remove(); };
  }, []);
  useEffect(() => {
    progress.setValue(0);
    if (reduceMotion || status === 'idle') return;
    // Desktop animate-spin / animate-pulse use Tailwind's 1s linear / 2s ease-in-out defaults.
    const animation = Animated.loop(status === 'running'
      ? Animated.timing(progress, { toValue: 1, duration: 1000, easing: Easing.linear, useNativeDriver: true, isInteraction: false })
      : Animated.sequence([
        Animated.timing(progress, { toValue: 1, duration: 1000, easing: Easing.bezier(0.4, 0, 0.6, 1), useNativeDriver: true, isInteraction: false }),
        Animated.timing(progress, { toValue: 0, duration: 1000, easing: Easing.bezier(0.4, 0, 0.6, 1), useNativeDriver: true, isInteraction: false }),
      ]));
    animation.start();
    return () => { animation.stop(); progress.setValue(0); };
  }, [progress, reduceMotion, status]);
  return progress;
}

// Native borders reproduce the desktop circle + quarter arc without an SVG dependency.
export function ChatStatusIndicator({ status, size = 12, decorative = false }: { status: SessionActivity; size?: number; decorative?: boolean }) {
  const progress = useActivityMotion(status);
  if (status === 'idle') return null;
  const awaiting = status === 'awaiting';
  const cap = { position: 'absolute' as const, width: size / 8, height: size / 8, borderRadius: size / 16, backgroundColor: colors.primary };
  const ring = { width: size * 0.875, height: size * 0.875, borderRadius: size, borderWidth: size / 8 };
  return <View accessible={!decorative} accessibilityRole="image" accessibilityLabel={awaiting ? 'Onay bekliyor' : 'Çalışıyor'}
    accessibilityElementsHidden={decorative} importantForAccessibility={decorative ? 'no-hide-descendants' : 'auto'} style={{ width: size, height: size, alignItems: 'center', justifyContent: 'center' }}>
    {awaiting ? <Animated.View style={[styles.dot, { opacity: progress.interpolate({ inputRange: [0, 1], outputRange: [1, 0.5] }) }]} />
      : <Animated.View style={{ width: size, height: size, alignItems: 'center', justifyContent: 'center', transform: [{ rotate: progress.interpolate({ inputRange: [0, 1], outputRange: ['0deg', '360deg'] }) }] }}>
        <View style={[styles.ring, ring, { borderColor: colors.primary, opacity: 0.25 }]} />
        <View style={[styles.ring, ring, { borderColor: 'transparent', borderTopColor: colors.primary, transform: [{ rotate: '45deg' }] }]} />
        <View style={[cap, { left: size * 0.4375, top: size * 0.0625 }]} />
        <View style={[cap, { left: size * 0.8125, top: size * 0.4375 }]} />
      </Animated.View>}
  </View>;
}

export function ProjectActivityBadge({ counts }: { counts: SessionActivityCounts }) {
  const label = describeSessionActivity(counts);
  if (!label) return null;
  return <View accessible accessibilityRole="image" accessibilityLabel={label} style={styles.badge}>
    {counts.working > 0 && <View style={styles.working}>
      <ChatStatusIndicator status="running" size={10} decorative />
      <Text style={[styles.count, { color: colors.primary }]}>{counts.working}</Text>
    </View>}
    {counts.awaitingApproval > 0 && <Text style={[styles.count, styles.awaiting]}>{counts.awaitingApproval}</Text>}
  </View>;
}

const styles = StyleSheet.create({
  ring: { position: 'absolute' },
  dot: { width: 7, height: 7, borderRadius: 3.5, backgroundColor: colors.warning },
  badge: { flexDirection: 'row', alignItems: 'center', gap: 6, flexShrink: 0 },
  working: { flexDirection: 'row', alignItems: 'center', gap: 4 },
  count: { ...sans('500'), fontSize: 11, lineHeight: 14, fontVariant: ['tabular-nums'] },
  awaiting: { minWidth: 16, borderRadius: 999, paddingHorizontal: 4, textAlign: 'center', color: colors.warning, backgroundColor: faded('warning', 0.15) },
});
