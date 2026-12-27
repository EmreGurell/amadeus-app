import type { ReactNode } from 'react';
import { KeyboardAvoidingView, Platform, StyleSheet, View } from 'react-native';
import { useKeyboardHeight } from '../hooks/use-keyboard-height.ts';

// Lifts its content above the keyboard. iOS uses KeyboardAvoidingView; on Android the keyboard's
// height is applied as bottom padding (it excludes the navigation bar, which the screen's own inset covers).
export function KeyboardAware({ children }: { children: ReactNode }) {
  const height = useKeyboardHeight();
  if (Platform.OS === 'ios') return <KeyboardAvoidingView style={styles.fill} behavior="padding">{children}</KeyboardAvoidingView>;
  return <View style={[styles.fill, { paddingBottom: height }]}>{children}</View>;
}

const styles = StyleSheet.create({ fill: { flex: 1, gap: 16 } });
