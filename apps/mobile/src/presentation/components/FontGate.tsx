import { Inter_400Regular, Inter_500Medium, Inter_600SemiBold, Inter_700Bold, useFonts } from '@expo-google-fonts/inter';
import type { ReactNode } from 'react';
import { View } from 'react-native';
import { fontsSettled } from '../font-family.ts';
import { colors } from '../theme.ts';

// Children render only after Inter is registered, so no screen flashes in the system font first.
// The placeholder uses the app background, so the native splash hands over without a white frame.
// A load error still opens the app (fontFamily falls back to the system font) instead of a permanent blank screen.
export function FontGate({ children }: { children: ReactNode }) {
  const [loaded, error] = useFonts({ Inter_400Regular, Inter_500Medium, Inter_600SemiBold, Inter_700Bold });
  if (!fontsSettled(loaded, error)) return <View style={{ flex: 1, backgroundColor: colors.background }} />;
  return <>{children}</>;
}
