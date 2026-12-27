import { useRouter } from 'expo-router';
import { Header } from '../src/presentation/components/Header.tsx';
import { PairingForm } from '../src/presentation/components/PairingForm.tsx';
import { Screen } from '../src/presentation/components/Screen.tsx';
import { usePairing } from '../src/presentation/hooks/use-pairing.ts';

export default function Pairing() {
  const router = useRouter();
  const pairing = usePairing(() => router.replace('/'));
  return <Screen>
    <Header />
    <PairingForm busy={pairing.busy} error={pairing.error} onSubmit={(input) => void pairing.pair(input)} />
  </Screen>;
}
