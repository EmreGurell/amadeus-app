import { useColorScheme } from 'react-native';
import { parse, SvgAst, type JsxAST } from 'react-native-svg';
import { resolveColor } from '../dynamic-color.ts';
import { iconGlyphs } from '../icon-glyphs.ts';

// The desktop's icon set (apps/dashboard-v2/src/components/icons) under the names it uses there, copied by
// scripts/desktop-assets.mjs. Names are plain strings so navigation.ts can name them under node --test.
export type IconName = keyof typeof iconGlyphs;

const parsed = new Map<IconName, JsxAST | null>();
function drawing(name: IconName): JsxAST | null {
  if (!parsed.has(name)) parsed.set(name, parse(iconGlyphs[name]));
  return parsed.get(name)!;
}

// `strokeWidth` is left from the line icons this set replaced: these are filled outlines, it has nothing to act on.
export function Icon({ name, size, color }: { name: IconName; size: number; color: string; strokeWidth?: number }) {
  const scheme = useColorScheme() === 'light' ? 'light' : 'dark';
  return <SvgAst ast={drawing(name)} override={{ width: size, height: size, color: resolveColor(color, scheme) }} />;
}
