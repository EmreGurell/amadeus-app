import { StyleSheet, View } from 'react-native';
import { Mark } from './Mark.tsx';

// The mark alone, for the moment before a page knows what to show.
export function Header() {
  return <View style={styles.header}><Mark size={56} /></View>;
}

const styles = StyleSheet.create({ header: { paddingTop: 44 } });
