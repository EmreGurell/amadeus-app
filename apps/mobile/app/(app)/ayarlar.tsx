import { useRouter } from 'expo-router';
import { useMemo } from 'react';
import { ScrollView, StyleSheet } from 'react-native';
import type { MobileConnectionConfig } from '../../src/domain/entities.ts';
import { accountRowsView } from '../../src/presentation/account-list-model.ts';
import { AccountsSection } from '../../src/presentation/components/AccountsSection.tsx';
import { ConnectedPanel } from '../../src/presentation/components/ConnectedPanel.tsx';
import { Header } from '../../src/presentation/components/Header.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { MacSection } from '../../src/presentation/components/MacSection.tsx';
import { ThemeSection } from '../../src/presentation/components/ThemeSection.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { useAccountList } from '../../src/presentation/hooks/use-account-list.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNativeBrands } from '../../src/presentation/hooks/use-native-brands.ts';

export default function Settings() {
  const router = useRouter();
  const { config, server, mac, active, forget } = useConnectionConfig();

  async function onForget(): Promise<void> {
    await forget();
    router.replace('/pairing');
  }

  return <Screen>
    <ScreenHeader title="Ayarlar" back="/" />
    {config && server
      ? <ScrollView style={styles.list} contentContainerStyle={styles.content}>
        <ConnectedPanel config={server} onForget={() => void onForget()} />
        <MacSection />
        <ThemeSection />
        <Accounts key={active} config={config} place={mac ? (active === 'mac' ? mac.name : 'Sunucu') : undefined} />
      </ScrollView>
      : <Header />}
  </Screen>;
}

function Accounts({ config, place }: { config: MobileConnectionConfig; place?: string }) {
  const { state, refresh } = useAccountList(config);
  const native = useNativeBrands(config);
  const rows = useMemo(
    () => state.status === 'ready' ? accountRowsView(state.accounts, (brand) => native.includes(brand)) : [],
    [state, native],
  );
  return <AccountsSection place={place} state={state} rows={rows} onRefresh={refresh} />;
}

const styles = StyleSheet.create({
  list: { marginTop: -16 },
  content: { paddingBottom: 32 },
});
