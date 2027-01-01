import { StyleSheet, Text } from 'react-native';
import type { AccountListState } from '../../application/account-list.ts';
import { ACCOUNTS_MANAGED_ON_DESKTOP, endpointText, type AccountRowView } from '../account-list-model.ts';
import { font } from '../font.ts';
import { icons } from '../navigation.ts';
import { colors, spacing, typography } from '../theme.ts';
import { ProviderLogo } from './ProviderLogo.tsx';
import { Section } from './Section.tsx';
import { SheetGroup, SheetRow } from './SheetRow.tsx';

// The paired server's accounts, read only: no add, edit or remove here (accounts are managed on the desktop).
export function AccountsSection({ place, state, rows, onRefresh }: {
  // Said only when the phone has two places.
  place?: string;
  state: AccountListState; rows: AccountRowView[]; onRefresh: () => void;
}) {
  return <Section title={place ? `Hesaplar · ${place}` : 'Hesaplar'}
    action={{ icon: icons.refresh, label: 'Hesapları yenile', onPress: onRefresh, disabled: state.status === 'loading' || (state.status === 'ready' && state.refreshing) }}>
    {state.status === 'error' ? <SheetGroup><SheetRow label="Hesaplar yüklenemedi" value="Tekrar dene" onPress={onRefresh} /></SheetGroup>
      : state.status === 'loading' ? null
        : rows.length === 0 ? <Text style={styles.note}>Hesap yok</Text>
          : <SheetGroup>{rows.map((row) => <SheetRow key={row.key} leading={<ProviderLogo brand={row.brand} size={24} />} label={row.brandLabel}
            detail={[row.name, row.kind, row.model, endpointText(row)].filter(Boolean).join(' · ')} value={row.statusLabel} />)}</SheetGroup>}
    <Text style={styles.note}>{ACCOUNTS_MANAGED_ON_DESKTOP}</Text>
  </Section>;
}

const styles = StyleSheet.create({
  note: { color: colors.mutedForeground, fontFamily: font.sans, fontSize: typography.fontSize.sm, lineHeight: typography.lineHeight.sm, paddingTop: spacing.sm },
});
