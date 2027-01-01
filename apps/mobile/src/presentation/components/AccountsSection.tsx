import { FlatList, StyleSheet, Text, View } from 'react-native';
import type { AccountListState } from '../../application/account-list.ts';
import { ACCOUNTS_MANAGED_ON_DESKTOP, endpointText, type AccountRowView } from '../account-list-model.ts';
import { font, sans } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, radius, spacing, typography } from '../theme.ts';
import { EmptyState } from './EmptyState.tsx';
import { IconButton } from './IconButton.tsx';
import { LoadFailed } from './LoadState.tsx';
import { ProviderLogo } from './ProviderLogo.tsx';

// The paired server's accounts, read only: no add, edit or remove here (accounts are managed on the desktop).
export function AccountsSection({ place, state, rows, onRefresh }: {
  // Said only when the phone has two places.
  place?: string;
  state: AccountListState; rows: AccountRowView[]; onRefresh: () => void;
}) {
  return <View style={styles.container}>
    <View style={styles.header}>
      <Text style={styles.section}>{place ? `Hesaplar · ${place}` : 'Hesaplar'}</Text>
      <IconButton icon={icons.refresh} label="Hesapları yenile" variant="plain" size={36}
        disabled={state.status === 'loading' || (state.status === 'ready' && state.refreshing)} onPress={onRefresh} />
    </View>
    {state.status === 'error' ? <LoadFailed title="Hesaplar yüklenemedi" onRetry={onRefresh} />
      : state.status === 'loading' ? <View style={styles.fill} />
        : rows.length === 0 ? <EmptyState icon="Users" title="Hesap yok" />
          : <FlatList data={rows} keyExtractor={(row) => row.key} renderItem={({ item }) => <AccountRow row={item} />} />}
    <Text style={styles.note}>{ACCOUNTS_MANAGED_ON_DESKTOP}</Text>
  </View>;
}

function AccountRow({ row }: { row: AccountRowView }) {
  const details = [row.kind, row.model, endpointText(row)].filter((part): part is string => Boolean(part));
  return <View style={styles.row} accessible accessibilityLabel={`${row.brandLabel}, ${row.name}, ${details.join(', ')}, ${row.statusLabel}`}>
    <ProviderLogo brand={row.brand} size={20} />
    <View style={styles.body}>
      <View style={styles.titleRow}>
        <Text style={styles.brand} numberOfLines={1}>{row.brandLabel}</Text>
        <Text style={[styles.status, !row.active && styles.statusOff]}>{row.statusLabel}</Text>
      </View>
      <Text style={styles.name} numberOfLines={1}>{row.name}</Text>
      <Text style={styles.meta} numberOfLines={1}>{details.join(' · ')}</Text>
    </View>
  </View>;
}

const styles = StyleSheet.create({
  container: { flex: 1, borderTopWidth: 1, borderTopColor: colors.border, paddingTop: spacing.lg, gap: spacing.xs },
  header: { flexDirection: 'row', justifyContent: 'space-between', alignItems: 'center' },
  section: { color: colors.mutedForeground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.sm },
  fill: { flex: 1 },
  row: {
    flexDirection: 'row', gap: spacing.md, alignItems: 'center', backgroundColor: colors.card,
    borderWidth: 1, borderColor: colors.border, borderRadius: radius.lg, padding: spacing.md, marginBottom: spacing.sm,
  },
  body: { flex: 1, gap: spacing.xs },
  titleRow: { flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: spacing.sm },
  brand: { flex: 1, color: colors.foreground, ...sans(typography.fontWeight.medium), fontSize: typography.fontSize.base },
  status: { color: colors.statusOnline, fontFamily: font.sans, fontSize: typography.fontSize.xs },
  statusOff: { color: colors.statusPaused },
  name: { color: colors.foreground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  meta: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm },
  note: { color: colors.textDim, fontFamily: font.sans, fontSize: typography.fontSize.xs, paddingTop: spacing.sm },
});
