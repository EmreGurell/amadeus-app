import type { ReactNode, Ref } from 'react';
import { useState } from 'react';
import { KeyboardAvoidingView, Modal, Platform, Pressable, ScrollView, StyleSheet, Text, useWindowDimensions, View } from 'react-native';
import { useSafeAreaInsets } from 'react-native-safe-area-context';
import { sans } from '../font.ts';
import { useKeyboardHeight } from '../hooks/use-keyboard-height.ts';
import { colors, radius, spacing, typography } from '../theme.ts';

// A plain Modal sheet (no gesture or animation package): dim backdrop, rounded
// top, content scrolls when long. Tapping the backdrop or the system back closes it.
export function BottomSheet({ visible, title, onClose, children, fixedHeight = false, header, scrollRef }: {
  visible: boolean; title?: string; onClose: () => void; children: ReactNode; fixedHeight?: boolean;
  header?: ReactNode; scrollRef?: Ref<ScrollView>;
}) {
  const insets = useSafeAreaInsets();
  // A sheet with text fields must stay above the keyboard; a Modal is outside the screen's own keyboard handling.
  const keyboard = useKeyboardHeight();
  // Whether Android already shrank the Modal window for the keyboard differs by version and flags, so measure it:
  // add the keyboard's height only when the Modal still covers (almost) the whole screen.
  const { height: windowHeight } = useWindowDimensions();
  const [rootHeight, setRootHeight] = useState(0);
  const lift = keyboard > 0 && rootHeight > windowHeight - keyboard / 2 ? keyboard : 0;
  const Root = Platform.OS === 'ios' ? KeyboardAvoidingView : View;
  return <Modal visible={visible} transparent animationType="slide" onRequestClose={onClose} statusBarTranslucent>
    <Root onLayout={(event) => setRootHeight(event.nativeEvent.layout.height)} style={[styles.root, { paddingBottom: lift }]} {...(Platform.OS === 'ios' ? { behavior: 'padding' as const } : {})}>
      <Pressable style={styles.backdrop} accessibilityRole="button" accessibilityLabel="Kapat" onPress={onClose} />
      <View style={[styles.sheet, fixedHeight && styles.fixedSheet, { paddingBottom: insets.bottom + spacing.lg }]}>
        <View style={styles.grabber} />
        {title ? <Text style={styles.title}>{title}</Text> : null}
        {header}
        <ScrollView ref={scrollRef} style={fixedHeight ? styles.fixedScroll : undefined} keyboardShouldPersistTaps="handled" bounces={false}>{children}</ScrollView>
      </View>
    </Root>
  </Modal>;
}

const styles = StyleSheet.create({
  root: { flex: 1, justifyContent: 'flex-end' },
  backdrop: { ...StyleSheet.absoluteFillObject, backgroundColor: colors.scrim },
  sheet: {
    maxHeight: '70%', backgroundColor: colors.card, borderTopLeftRadius: radius['2xl'], borderTopRightRadius: radius['2xl'],
    paddingHorizontal: spacing.lg, paddingTop: spacing.sm, borderWidth: 1, borderColor: colors.border,
  },
  fixedSheet: { height: '70%' },
  fixedScroll: { flex: 1, minHeight: 0 },
  grabber: { alignSelf: 'center', width: 36, height: 4, borderRadius: 2, backgroundColor: colors.textDim, marginBottom: spacing.md },
  title: {
    color: colors.foreground, ...sans(typography.fontWeight.semibold), fontSize: typography.fontSize.md,
    paddingBottom: spacing.md,
  },
});
