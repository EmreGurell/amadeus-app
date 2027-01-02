import * as LocalAuthentication from 'expo-local-authentication';
import { Alert } from 'react-native';

/** Asks for Face ID (or the phone's passcode) before something that lets a bot act without asking; `reason` says what.
 *  A phone without a lock can only be asked. */
export async function confirmOwner(reason: string): Promise<boolean> {
  try {
    if (await LocalAuthentication.getEnrolledLevelAsync() !== LocalAuthentication.SecurityLevel.NONE) {
      return (await LocalAuthentication.authenticateAsync({ promptMessage: reason, cancelLabel: 'Vazgeç' })).success;
    }
  } catch { return false; }
  return new Promise((resolve) => Alert.alert(reason, 'Bot bundan sonra bu işleri sormadan yapar.', [
    { text: 'Vazgeç', style: 'cancel', onPress: () => resolve(false) },
    { text: 'Devam et', onPress: () => resolve(true) },
  ], { onDismiss: () => resolve(false) }));
}
