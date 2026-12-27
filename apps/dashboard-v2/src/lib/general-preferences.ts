export const THEME_PRESETS = ["ventura", "classic"] as const;
export type ThemePreset = (typeof THEME_PRESETS)[number];
export const ACCENT_PALETTES = ["red", "indigo", "teal", "rose", "amber"] as const;
export type AccentPalette = (typeof ACCENT_PALETTES)[number];
// The look of the Beautiful UI components: "amadeus" maps their tokens to the app theme, "original" brings back
// the upstream values (html[data-bui-theme="original"], see beautiful-ui.css).
export const COMPONENT_LOOKS = ["amadeus", "original"] as const;
export type ComponentLook = (typeof COMPONENT_LOOKS)[number];

export interface GeneralDisplayPreferences {
  fontFamily: string;
  reduceMotion: boolean;
  theme: ThemePreset;
  accent: AccentPalette;
  componentLook: ComponentLook;
}

export const MAX_FONT_FAMILY_LENGTH = 80;

const DISPLAY_PREFERENCES_KEY = "amadeus.v2.general.display";
const DISPLAY_PREFERENCES_EVENT = "amadeus:general-display-preferences";
const REDUCED_MOTION_QUERY = "(prefers-reduced-motion: reduce)";

const DEFAULT_DISPLAY_PREFERENCES: GeneralDisplayPreferences = {
  fontFamily: "",
  reduceMotion: false,
  theme: "ventura",
  accent: "red",
  componentLook: "amadeus",
};

function pick<T extends string>(options: readonly T[], value: unknown, fallback: T): T {
  return options.includes(value as T) ? value as T : fallback;
}

let displayPreferencesOverride: GeneralDisplayPreferences | null = null;

export function readGeneralDisplayPreferences(): GeneralDisplayPreferences {
  if (displayPreferencesOverride) return displayPreferencesOverride;
  try {
    const stored = window.localStorage.getItem(DISPLAY_PREFERENCES_KEY);
    if (!stored) return DEFAULT_DISPLAY_PREFERENCES;
    const parsed = JSON.parse(stored) as Partial<GeneralDisplayPreferences>;
    return {
      fontFamily: typeof parsed.fontFamily === "string" ? parsed.fontFamily.slice(0, MAX_FONT_FAMILY_LENGTH) : "",
      reduceMotion: parsed.reduceMotion === true,
      theme: pick(THEME_PRESETS, parsed.theme, DEFAULT_DISPLAY_PREFERENCES.theme),
      accent: pick(ACCENT_PALETTES, parsed.accent, DEFAULT_DISPLAY_PREFERENCES.accent),
      componentLook: pick(COMPONENT_LOOKS, parsed.componentLook, DEFAULT_DISPLAY_PREFERENCES.componentLook),
    };
  } catch {
    return DEFAULT_DISPLAY_PREFERENCES;
  }
}

function systemPrefersReducedMotion(): boolean {
  try {
    return window.matchMedia?.(REDUCED_MOTION_QUERY).matches === true;
  } catch {
    return false;
  }
}

export function prefersReducedMotion(): boolean {
  return readGeneralDisplayPreferences().reduceMotion || systemPrefersReducedMotion();
}

export function applyGeneralDisplayPreferences(preferences = readGeneralDisplayPreferences()): void {
  if (typeof document === "undefined") return;
  const family = preferences.fontFamily.trim();
  const stack = family
    ? `${JSON.stringify(family)}, ui-monospace, SFMono-Regular, Menlo, monospace`
    : "ui-monospace, SFMono-Regular, Menlo, monospace";
  document.documentElement.style.setProperty("--chat-font-family", stack);
  document.documentElement.dataset.themePreset = preferences.theme;
  document.documentElement.dataset.accent = preferences.accent;
  if (preferences.componentLook === "original") document.documentElement.dataset.buiTheme = "original";
  else delete document.documentElement.dataset.buiTheme;
  if (preferences.reduceMotion || systemPrefersReducedMotion()) {
    document.documentElement.dataset.reducedMotion = "true";
  } else {
    delete document.documentElement.dataset.reducedMotion;
  }
  window.dispatchEvent(new Event(DISPLAY_PREFERENCES_EVENT));
}

export function writeGeneralDisplayPreferences(preferences: GeneralDisplayPreferences): void {
  const next: GeneralDisplayPreferences = {
    fontFamily: preferences.fontFamily.slice(0, MAX_FONT_FAMILY_LENGTH),
    reduceMotion: preferences.reduceMotion,
    theme: preferences.theme,
    accent: preferences.accent,
    componentLook: pick(COMPONENT_LOOKS, preferences.componentLook, DEFAULT_DISPLAY_PREFERENCES.componentLook),
  };
  try {
    window.localStorage.setItem(DISPLAY_PREFERENCES_KEY, JSON.stringify(next));
    displayPreferencesOverride = null;
  } catch {
    displayPreferencesOverride = next;
  }
  applyGeneralDisplayPreferences(next);
}

export function watchReducedMotion(callback: (reduced: boolean) => void): () => void {
  const update = () => callback(prefersReducedMotion());
  window.addEventListener(DISPLAY_PREFERENCES_EVENT, update);
  update();
  return () => window.removeEventListener(DISPLAY_PREFERENCES_EVENT, update);
}

if (typeof window !== "undefined") {
  const motionQuery = window.matchMedia?.(REDUCED_MOTION_QUERY);
  const updateMotionPreference = () => applyGeneralDisplayPreferences();
  if (motionQuery?.addEventListener) motionQuery.addEventListener("change", updateMotionPreference);
  else motionQuery?.addListener(updateMotionPreference);
  window.addEventListener("storage", (event) => {
    if (event.key !== DISPLAY_PREFERENCES_KEY) return;
    displayPreferencesOverride = null;
    applyGeneralDisplayPreferences();
  });
}
