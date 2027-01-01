import { Stack, useRouter } from 'expo-router';
import { useCallback, useEffect, useState } from 'react';
import { StatusBar } from 'expo-status-bar';
import { GestureHandlerRootView } from 'react-native-gesture-handler';
import { SafeAreaProvider } from 'react-native-safe-area-context';
import { FontGate } from '../src/presentation/components/FontGate.tsx';
import { Splash } from '../src/presentation/components/Splash.tsx';
import { themeChoice } from '../src/presentation/container.ts';
import { configureNotifications, useNotificationOpen } from '../src/presentation/notifications.ts';
import { colors } from '../src/presentation/theme.ts';

export default function RootLayout() {
  const router = useRouter();
  useEffect(() => { configureNotifications(); }, []);
  // The stored theme is in place before the first screen, or a light one would start black.
  const [themed, setThemed] = useState(false);
  useEffect(() => { void themeChoice.load().finally(() => setThemed(true)); }, []);
  useNotificationOpen(useCallback((href: string) => router.navigate(href as never), [router]));
  return <GestureHandlerRootView style={{ flex: 1, backgroundColor: colors.background }}>
    <SafeAreaProvider>
      <StatusBar style="auto" />
      <FontGate>
        {themed && <Stack screenOptions={{ headerShown: false, contentStyle: { backgroundColor: colors.background } }}>
          <Stack.Screen name="(app)" />
          <Stack.Screen name="pairing" />
          <Stack.Screen name="tasks/[id]" />
        </Stack>}
      </FontGate>
      {themed && <Splash />}
    </SafeAreaProvider>
  </GestureHandlerRootView>;
}
