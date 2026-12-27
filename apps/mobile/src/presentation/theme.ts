// Kaynak: apps/dashboard-v2/src/index.css :root, Klasik tema üstüne (html[data-theme-preset="classic"], :226-235);
// parity testi theme.test.ts
export const colorScheme = 'dark' as const;

const palette = {
  // Classic override: index.css:231 --workspace-background (:root:77 Ventura değeri #060606).
  background: '#131314',
  foreground: '#f0f0f1',
  card: '#161617',
  // Classic override: index.css:232 --popover (:root'ta yarı saydam oklch cam).
  popover: '#1a1a1b',
  primary: '#f0f0f1',
  primaryForeground: '#0e0f11',
  secondary: '#1f1f20',
  // index.css:86 --secondary-foreground (:root; Classic does not override it).
  secondaryForeground: '#f0f0f1',
  muted: '#1f1f20',
  mutedForeground: '#a5a5a8',
  accent: '#1f1f20',
  destructive: '#ff5c5c',
  border: '#2e2e30',
  input: '#3a3a3c',
  ring: '#9b9ba0',
  surface: '#1f1f20',
  surfaceRaised: '#161617',
  composerSurface: '#242425',
  pickerBorder: '#2b2b2c',
  pickerInput: '#111112',
  pickerSelected: '#29292a',
  pickerChip: '#2c2c2d',
  panelBorder: '#2a2a2b',
  textDim: '#8c8c90',
  success: '#f0f0f1',
  error: '#ff5c5c',
  warning: '#c9973f',
  errorSoft: '#ff8585',
  avatar: '#7c5cff',
  // index.css:137 --brand-openrouter (Classic).
  brandOpenrouter: '#94A3B8',
  composerInk: '#0e0f11',
  // Classic index.css:233 --sidebar is rgb(20 20 21 / 0.7) on desktop (translucent over the window); opaque here.
  sidebar: '#141415',
  // index.css:181 --overlay-scrim; drawer/bottom sheet backdrop.
  scrim: 'rgba(0,0,0,0.52)',
  // index.css:304 .sidebar-scroll-content --muted-foreground (section headings).
  sidebarHeading: '#d6d6da',
  sidebarBorder: '#262627',
  // index.css:305 --sidebar-thread-rest; app-sidebar.tsx:389,481 chat/group rows.
  sidebarThreadRest: '#a9aab1',
  // index.css:274 --sidebar-nav-rest; app-sidebar.tsx:301 project rows.
  sidebarNavRest: '#a5a5a8',
  // unread: hard-coded in app-sidebar.tsx (bg-[#60a5fa]), not a :root variable.
  unread: '#60a5fa',
} as const;

export const colors = {
  ...palette,
  // Desktop nav uses data-[active=true]:bg-surface (app-sidebar.tsx); --surface = #1f1f20 (index.css).
  sidebarActive: palette.surface,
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
  sm: 6,
  md: 8,
  lg: 10,
  xl: 14,
  '2xl': 18,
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
  fontSize: { xs: 11, sm: 12, base: 14, md: 15, lg: 17, xl: 20 },
  lineHeight: { xs: 16, sm: 16, base: 20, md: 22, lg: 24, xl: 28 },
  fontWeight: { regular: '400', medium: '500', semibold: '600' },
} as const;
