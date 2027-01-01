import { useRef, useState, type ComponentRef, type ReactNode } from 'react';
import { KeyboardAvoidingView, Platform, StyleSheet, View } from 'react-native';
import { useKeyboardHeight } from '../hooks/use-keyboard-height.ts';

// Space left between the content and the keyboard.
const GAP = 8;

// Lifts its content above the keyboard. iOS uses KeyboardAvoidingView; on Android the keyboard's
// height is applied as bottom padding (it excludes the navigation bar, which the screen's own inset covers).
export function KeyboardAware({ children }: { children: ReactNode }) {
  const height = useKeyboardHeight();
  // KeyboardAvoidingView takes its place in its parent for its place on the screen, so it lifted too little by what
  // is above that parent (the status bar, a banner) and the composer stayed partly under the keyboard.
  const view = useRef<ComponentRef<typeof View>>(null);
  const [above, setAbove] = useState(0);
  if (Platform.OS === 'ios') {
    return <View ref={view} style={styles.fill} onLayout={() => view.current?.measureInWindow((_x, y) => setAbove(y))}>
      <KeyboardAvoidingView style={styles.fill} behavior="padding" keyboardVerticalOffset={above + GAP}>{children}</KeyboardAvoidingView>
    </View>;
  }
  return <View style={[styles.fill, { paddingBottom: height }]}>{children}</View>;
}

const styles = StyleSheet.create({ fill: { flex: 1, gap: 16 } });
