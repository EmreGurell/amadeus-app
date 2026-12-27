import { useRouter } from 'expo-router';
import { useMemo } from 'react';
import type { MobileConnectionConfig } from '../../src/domain/entities.ts';
import { accountRowsView } from '../../src/presentation/account-list-model.ts';
import { AccountsSection } from '../../src/presentation/components/AccountsSection.tsx';
import { ConnectedPanel } from '../../src/presentation/components/ConnectedPanel.tsx';
import { Header } from '../../src/presentation/components/Header.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { useAccountList } from '../../src/presentation/hooks/use-account-list.ts';
import { useConnectionConfig } from '../../src/presentation/hooks/use-connection-config.ts';
import { useNativeBrands } from '../../src/presentation/hooks/use-native-brands.ts';

export default function Settings() {
  const router = useRouter();
  const { config, forget } = useConnectionConfig();

  async function onForget(): Promise<void> {
    await forget();
    router.replace('/pairing');
  }

  return <Screen>
    <ScreenHeader title="Ayarlar" />
    {config
      ? <>
        <ConnectedPanel config={config} onForget={() => void onForget()} />
        <Accounts config={config} />
      </>
      : <Header />}
  </Screen>;
}

function Accounts({ config }: { config: MobileConnectionConfig }) {
  const { state, refresh } = useAccountList(config);
  const native = useNativeBrands(config);
  const rows = useMemo(
    () => state.status === 'ready' ? accountRowsView(state.accounts, (brand) => native.includes(brand)) : [],
    [state, native],
  );
  return <AccountsSection state={state} rows={rows} onRefresh={refresh} />;
}
