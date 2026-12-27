import { useEffect, useState } from 'react';
import { Keyboard, Platform } from 'react-native';

// Android only (edge-to-edge does not resize the window for the keyboard, and KeyboardAvoidingView measured short);
// iOS callers use KeyboardAvoidingView and get 0 here. The height excludes the navigation bar.
export function useKeyboardHeight(): number {
  const [height, setHeight] = useState(0);
  useEffect(() => {
    if (Platform.OS !== 'android') return;
    // The keyboard may already be up when this mounts (fast refresh, a remount while typing).
    setHeight(Keyboard.metrics()?.height ?? 0);
    const show = Keyboard.addListener('keyboardDidShow', (event) => setHeight(event.endCoordinates.height));
    const hide = Keyboard.addListener('keyboardDidHide', () => setHeight(0));
    return () => { show.remove(); hide.remove(); };
  }, []);
  return height;
}
