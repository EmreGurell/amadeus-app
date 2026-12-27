import { StyleSheet, View } from 'react-native';
import type { ConnectionState } from '../../domain/entities.ts';
import { connectionStateLabel } from '../format.ts';
import { colors } from '../theme.ts';

const DOT_SIZE = 10;

// The connection state as a single dot (label only for screen readers),
// replacing the old status line under the title.
export function StatusDot({ state }: { state: ConnectionState }) {
  return <View
    accessible accessibilityLabel={connectionStateLabel(state)}
    style={[styles.dot, { backgroundColor: state === 'online' ? colors.statusOnline : colors.statusOffline }]}
  />;
}

const styles = StyleSheet.create({ dot: { width: DOT_SIZE, height: DOT_SIZE, borderRadius: DOT_SIZE / 2, marginRight: DOT_SIZE } });
