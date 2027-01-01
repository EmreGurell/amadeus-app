// React Native does not resolve fontWeight for custom font files, so every weight is its own family name.
// Names match the exports of @expo-google-fonts/inter (desktop: Inter Variable, index.css:10).
export type SansWeight = '400' | '500' | '600' | '700';

export const sansFamilies: Record<SansWeight, string> = {
  '400': 'Inter_400Regular',
  '500': 'Inter_500Medium',
  '600': 'Inter_600SemiBold',
  '700': 'Inter_700Bold',
};

// useFonts returns [loaded, error]; either one means loading is over.
export function fontsSettled(loaded: boolean, error: Error | null): boolean {
  return loaded || error !== null;
}

// Spread into a style: `...sans('500')`. Never put fontWeight next to it; it would be ignored or synthesize bold.
export function sans(weight: SansWeight = '400'): { fontFamily: string } {
  return { fontFamily: sansFamilies[weight] };
}
