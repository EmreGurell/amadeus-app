import type { KeyValueStore } from '../domain/repositories.ts';

// The theme the person picked in Ayarlar. Kept on the phone, not on the server.
export const THEME_CHOICES = ['dark', 'light', 'system'] as const;
export type ThemeChoice = (typeof THEME_CHOICES)[number];
export const themeChoiceLabel: Record<ThemeChoice, string> = { dark: 'Siyah', light: 'Açık', system: 'Sistem' };

const KEY = 'amadeus.theme';

export function createThemeChoice({ storage, apply }: { storage: KeyValueStore; apply: (choice: ThemeChoice) => void }) {
  let current: ThemeChoice = 'dark';
  let loading: Promise<void> | null = null;
  let picked = false;
  const listeners = new Set<() => void>();
  const use = (choice: ThemeChoice) => { current = choice; apply(choice); listeners.forEach((tell) => tell()); };
  return {
    get: () => current,
    subscribe: (tell: () => void) => { listeners.add(tell); return () => { listeners.delete(tell); }; },
    // Once per start. A choice made while it reads wins; an unreadable or unknown one is the black theme.
    load: () => loading ??= storage.get(KEY).catch(() => null).then((stored) => {
      if (!picked) use(THEME_CHOICES.find((choice) => choice === stored) ?? 'dark');
    }),
    // Applied at once; a failed write only means the next start forgets it.
    set: (choice: ThemeChoice) => { picked = true; use(choice); void storage.set(KEY, choice).catch(() => {}); },
  };
}
