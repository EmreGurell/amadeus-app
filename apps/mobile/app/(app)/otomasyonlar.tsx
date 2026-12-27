import { EmptyState } from '../../src/presentation/components/EmptyState.tsx';
import { Screen } from '../../src/presentation/components/Screen.tsx';
import { ScreenHeader } from '../../src/presentation/components/ScreenHeader.tsx';
import { drawerItems } from '../../src/presentation/navigation.ts';

export default function Automations() {
  const { icon } = drawerItems[1];
  return <Screen>
    <ScreenHeader title="Otomasyonlar" />
    <EmptyState icon={icon} title="Yakında" />
  </Screen>;
}
