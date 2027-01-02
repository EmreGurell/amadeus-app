import type { ReactNode, Ref } from 'react';
import { useEffect, useRef, useState } from 'react';
import { Animated, KeyboardAvoidingView, Modal, Platform, Pressable, type ScrollView as ScrollViewRef, StyleSheet, Text, useWindowDimensions, View } from 'react-native';
import { Gesture, GestureDetector, GestureHandlerRootView, ScrollView, type GestureType } from 'react-native-gesture-handler';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { sans } from '../font.ts';
import { useKeyboardHeight } from '../hooks/use-keyboard-height.ts';
import { colors, spacing, typography } from '../theme.ts';

// Pulled this far, or thrown down this fast, a sheet closes.
const PULL_CLOSES = 110;
const FLING_CLOSES = 800;

// The page darkens while the sheet comes up from below; its content scrolls when long. Tapping the dark part, the
// system back or pulling the sheet down (from its content too, once that is at its top) closes it.
export function BottomSheet({ visible, title, onClose, children, fixedHeight = false, header, scrollRef }: {
  visible: boolean; title?: string; onClose: () => void; children: ReactNode; fixedHeight?: boolean;
  header?: ReactNode; scrollRef?: Ref<ScrollViewRef>;
}) {
  const insets = useSafeAreaInsets();
  // A sheet with text fields must stay above the keyboard; a Modal is outside the screen's own keyboard handling.
  const keyboard = useKeyboardHeight();
  // Whether Android already shrank the Modal window for the keyboard differs by version and flags, so measure it:
  // add the keyboard's height only when the Modal still covers (almost) the whole screen.
  const { height: windowHeight } = useWindowDimensions();
  const [rootHeight, setRootHeight] = useState(0);
  const lift = keyboard > 0 && rootHeight > windowHeight - keyboard / 2 ? keyboard : 0;
  const rise = useRef(new Animated.Value(0)).current;
  const pull = useRef(new Animated.Value(0)).current;
  useEffect(() => {
    if (!visible) return;
    rise.setValue(0);
    pull.setValue(0);
    Animated.spring(rise, { toValue: 1, useNativeDriver: true, stiffness: 320, damping: 34, mass: 1 }).start();
  }, [visible, rise]);
  const now = useRef({ visible, onClose });
  now.current = { visible, onClose };
  const scrolled = useRef(0);
  // Where the finger was when the content reached its top; null while the content still scrolls.
  const from = useRef<number | null>(null);
  const dragRef = useRef<GestureType | undefined>(undefined);
  const back = () => Animated.spring(pull, { toValue: 0, useNativeDriver: true, stiffness: 320, damping: 34, mass: 1 }).start();
  const drag = Gesture.Pan().runOnJS(true).activeOffsetY(8).failOffsetY(-8).failOffsetX([-24, 24]).withRef(dragRef)
    .onStart(() => { from.current = null; })
    .onUpdate(({ translationY }) => {
      if (scrolled.current > 0) { from.current = null; pull.setValue(0); return; }
      from.current ??= translationY;
      pull.setValue(Math.max(0, translationY - from.current));
    })
    .onEnd(({ translationY, velocityY }) => {
      const pulled = from.current === null ? 0 : translationY - from.current;
      if (pulled < PULL_CLOSES && !(pulled > 24 && velocityY > FLING_CLOSES)) { back(); return; }
      Animated.timing(pull, { toValue: windowHeight, duration: 180, useNativeDriver: true }).start(() => {
        now.current.onClose();
        // One that may not close now comes back.
        setTimeout(() => { if (now.current.visible) back(); }, 300);
      });
    })
    .onFinalize((_event, done) => { if (!done) back(); });
  const Root = Platform.OS === 'ios' ? KeyboardAvoidingView : View;
  return <Modal visible={visible} transparent animationType="fade" onRequestClose={onClose} statusBarTranslucent>
    <GestureHandlerRootView style={styles.whole}><Root onLayout={(event) => setRootHeight(event.nativeEvent.layout.height)} style={[styles.root, { paddingBottom: lift }]} {...(Platform.OS === 'ios' ? { behavior: 'padding' as const } : {})}>
      <Pressable style={styles.backdrop} accessibilityRole="button" accessibilityLabel="Kapat" onPress={onClose} />
      <GestureDetector gesture={drag}><Animated.View style={[styles.sheet, fixedHeight && styles.fixedSheet, { paddingBottom: insets.bottom + spacing.md },
        { transform: [{ translateY: rise.interpolate({ inputRange: [0, 1], outputRange: [windowHeight * 0.4, 0] }) }, { translateY: pull }] }]}>
        <View style={styles.grabber} />
        {title ? <Text accessibilityRole="header" numberOfLines={1} style={styles.title}>{title}</Text> : null}
        {header}
        <ScrollView ref={scrollRef as never} simultaneousHandlers={[dragRef]} scrollEventThrottle={16} onScroll={({ nativeEvent }) => { scrolled.current = nativeEvent.contentOffset.y; }} style={fixedHeight ? styles.fixedScroll : undefined} keyboardShouldPersistTaps="handled" bounces={false}>{children}</ScrollView>
      </Animated.View></GestureDetector>
    </Root></GestureHandlerRootView>
  </Modal>;
}

const styles = StyleSheet.create({
  whole: { flex: 1 },
  root: { flex: 1, justifyContent: 'flex-end' },
  backdrop: { ...StyleSheet.absoluteFillObject, backgroundColor: colors.scrim },
  sheet: {
    maxHeight: '78%', backgroundColor: colors.background, borderTopLeftRadius: 36, borderTopRightRadius: 36,
    paddingHorizontal: spacing.xl, paddingTop: 10,
    // On black the darkened page and the sheet are the same colour; the line says where it begins.
    borderTopWidth: 1, borderLeftWidth: 1, borderRightWidth: 1, borderColor: colors.border,
  },
  fixedSheet: { height: '78%' },
  fixedScroll: { flex: 1, minHeight: 0 },
  grabber: { alignSelf: 'center', width: 38, height: 5, borderRadius: 2.5, backgroundColor: colors.pickerSelected, marginBottom: spacing.md },
  title: { color: colors.foreground, textAlign: 'center', ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.base, lineHeight: 30, marginBottom: spacing.md },
});
