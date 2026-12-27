import { Redirect, usePathname } from 'expo-router';
import { EmptyState } from '../src/presentation/components/EmptyState.tsx';
import { Screen } from '../src/presentation/components/Screen.tsx';

// A path no screen matches (a stale deep link, a route left over from an older
// build) lands on the start screen instead of expo-router's "Unmatched Route"
// page. '/' itself is never redirected, so a broken route table cannot loop.
export default function NotFound() {
  const pathname = usePathname();
  if (pathname === '/') {
    return <Screen><EmptyState icon="CircleAlert" title="Sayfa bulunamadı" /></Screen>;
  }
  return <Redirect href="/" />;
}
