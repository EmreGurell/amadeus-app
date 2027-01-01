// The same colour in both themes. On iOS the system picks by the window's theme, so styles made once at start
// (StyleSheet.create) follow a theme change by themselves; Android has no such colour and stays on the black theme.
interface ReactNativeColors { Platform: { OS: string }; DynamicColorIOS(tuple: { dark: string; light: string }): unknown }
declare const require: undefined | ((id: 'react-native') => ReactNativeColors);

// node --test loads this file as an ES module, where `require` does not exist.
const native = typeof require === 'undefined' ? null : require('react-native');

// Typed as a string because that is what every style takes; on iOS it is an object, see resolveColor.
export function dynamicColor(dark: string, light: string): string {
  return native?.Platform.OS === 'ios' ? native.DynamicColorIOS({ dark, light }) as string : dark;
}

/** The plain string for drawings that need one (SVG). */
export function resolveColor(color: string, scheme: 'dark' | 'light'): string {
  const dynamic = (color as unknown as { dynamic?: Record<'dark' | 'light', string> }).dynamic;
  return typeof color === 'string' || !dynamic ? color : dynamic[scheme];
}
