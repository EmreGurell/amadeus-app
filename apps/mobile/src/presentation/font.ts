import { Platform } from 'react-native';
import { sansFamilies } from './font-family.ts';

export { sans, sansFamilies, type SansWeight } from './font-family.ts';

export const font = {
  sans: sansFamilies['400'],
  mono: Platform.select({ ios: 'Menlo', android: 'monospace', default: 'monospace' }),
} as const;
