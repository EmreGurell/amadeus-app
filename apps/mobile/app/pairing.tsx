import { useRouter } from 'expo-router';
import { PairingForm } from '../src/presentation/components/PairingForm.tsx';
import { usePairing } from '../src/presentation/hooks/use-pairing.ts';

export default function Pairing() {
  const router = useRouter();
  const pairing = usePairing(() => router.replace('/'));
  return <PairingForm busy={pairing.busy} error={pairing.error} onSubmit={(input) => void pairing.pair(input)} />;
}
