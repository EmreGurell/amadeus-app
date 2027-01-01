import { useEffect, useState } from 'react';
import { Keyboard, Platform } from 'react-native';

/** Whether the keyboard is up (on iOS: on its way up), for what makes room for it. */
export function useKeyboardOpen(): boolean {
  const [open, setOpen] = useState(() => Keyboard.isVisible());
  useEffect(() => {
    const ios = Platform.OS === 'ios';
    const show = Keyboard.addListener(ios ? 'keyboardWillShow' : 'keyboardDidShow', () => setOpen(true));
    const hide = Keyboard.addListener(ios ? 'keyboardWillHide' : 'keyboardDidHide', () => setOpen(false));
    // A screen that replaced the one with the field can miss the first half of the closing.
    const hidden = Keyboard.addListener('keyboardDidHide', () => setOpen(false));
    setOpen(Keyboard.isVisible());
    return () => { show.remove(); hide.remove(); hidden.remove(); };
  }, []);
  return open;
}
