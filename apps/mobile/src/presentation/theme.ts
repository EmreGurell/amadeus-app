import { dynamicColor } from './dynamic-color.ts';

// The phone's own look (Penpot "Amadeus Mobil" and "Amadeus Mobil · Siyah", chosen 2027-01-01): no accent colour, and
// red is kept for what failed. Each token is [black theme, light theme].
const tokens = {
  background: ['#000000', '#ffffff'],
  foreground: ['#f5f5f5', '#161616'],
  card: ['#141414', '#ffffff'],
  popover: ['#141414', '#ffffff'],
  primary: ['#f5f5f5', '#161616'],
  primaryForeground: ['#000000', '#ffffff'],
  secondary: ['#1c1c1c', '#f4f4f4'],
  secondaryForeground: ['#f5f5f5', '#161616'],
  muted: ['#1c1c1c', '#f4f4f4'],
  mutedForeground: ['#9a9a9a', '#6b6b6b'],
  accent: ['#1c1c1c', '#f4f4f4'],
  destructive: ['#ff6b6b', '#c62828'],
  border: ['#262626', '#e8e8e8'],
  input: ['#3a3a3a', '#d6d6d6'],
  ring: ['#9a9a9a', '#6b6b6b'],
  surface: ['#1c1c1c', '#f4f4f4'],
  surfaceRaised: ['#141414', '#ffffff'],
  composerSurface: ['#141414', '#ffffff'],
  pickerBorder: ['#262626', '#e8e8e8'],
  pickerInput: ['#141414', '#f4f4f4'],
  pickerSelected: ['#2c2c2c', '#e8e8e8'],
  pickerChip: ['#2c2c2c', '#e8e8e8'],
  panelBorder: ['#262626', '#e8e8e8'],
  textDim: ['#8c8c8c', '#6f6f6f'],
  success: ['#f5f5f5', '#161616'],
  error: ['#ff6b6b', '#c62828'],
  // No amber: what waits or runs is told by its words and its dot, in the text colour.
  warning: ['#f5f5f5', '#161616'],
  errorSoft: ['#ff8a8a', '#b3261e'],
  avatar: ['#2c2c2c', '#e8e8e8'],
  // The provider's own mark keeps its colour.
  brandOpenrouter: ['#94a3b8', '#64748b'],
  composerInk: ['#000000', '#ffffff'],
  sidebar: ['#000000', '#ffffff'],
  sidebarHeading: ['#9a9a9a', '#6b6b6b'],
  sidebarBorder: ['#262626', '#e8e8e8'],
  sidebarThreadRest: ['#f5f5f5', '#161616'],
  sidebarNavRest: ['#f5f5f5', '#161616'],
  sidebarActive: ['#2c2c2c', '#e8e8e8'],
  unread: ['#f5f5f5', '#161616'],
} as const satisfies Record<string, readonly [string, string]>;

export type ColorToken = keyof typeof tokens;
export type ColorScheme = 'dark' | 'light';

/** A token's "#rrggbb" in one theme. */
export function tokenHex(token: ColorToken, scheme: ColorScheme): string {
  return tokens[token][scheme === 'dark' ? 0 : 1];
}

// "#rrggbb" + alpha 0..1 -> rgba().
export function withAlpha(hex: string, alpha: number): string {
  const value = hex.replace('#', '');
  const channel = (start: number) => parseInt(value.slice(start, start + 2), 16);
  return `rgba(${channel(0)},${channel(2)},${channel(4)},${alpha})`;
}

/** A token seen through, in both themes. Never append an alpha to `colors.x`: on iOS it is not a string. */
export function faded(token: ColorToken, alpha: number): string {
  return dynamicColor(withAlpha(tokens[token][0], alpha), withAlpha(tokens[token][1], alpha));
}

const palette = {
  ...(Object.fromEntries(Object.entries(tokens).map(([name, [dark, light]]) => [name, dynamicColor(dark, light)])) as Record<ColorToken, string>),
  scrim: dynamicColor('rgba(0,0,0,0.6)', 'rgba(0,0,0,0.32)'),
};

export const colors = {
  ...palette,
  textPrimary: palette.foreground,
  textSecondary: palette.mutedForeground,
  textMuted: palette.mutedForeground,
  label: palette.mutedForeground,
  eyebrow: palette.mutedForeground,
  inputBackground: palette.pickerInput,
  inputBorder: palette.pickerBorder,
  placeholder: palette.textDim,
  buttonBackground: palette.primary,
  buttonText: palette.primaryForeground,
  borderMuted: palette.panelBorder,
  divider: palette.border,
  statusOffline: palette.error,
  statusOnline: palette.success,
  statusRunning: palette.warning,
  statusDone: palette.success,
  statusError: palette.error,
  statusPaused: palette.mutedForeground,
  statusPending: palette.textDim,
} as const;

export const radius = {
  sm: 8,
  md: 10,
  lg: 16,
  xl: 20,
  '2xl': 24,
} as const;

export const spacing = {
  xs: 4,
  sm: 8,
  md: 12,
  lg: 16,
  xl: 20,
  '2xl': 24,
  '3xl': 32,
} as const;

export const typography = {
  fontSize: { xs: 13, sm: 15, base: 17, md: 17, lg: 20, xl: 28 },
  lineHeight: { xs: 18, sm: 21, base: 25, md: 25, lg: 27, xl: 34 },
  fontWeight: { regular: '400', medium: '500', semibold: '600', bold: '700' },
} as const;
