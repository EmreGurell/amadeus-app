import { Alert } from 'react-native';

/** The short question before something is deleted for good. */
export const confirmDelete = (title: string, text: string): Promise<boolean> => new Promise((resolve) => Alert.alert(title, text, [
  { text: 'Vazgeç', style: 'cancel', onPress: () => resolve(false) },
  { text: 'Sil', style: 'destructive', onPress: () => resolve(true) },
], { cancelable: true, onDismiss: () => resolve(false) }));
