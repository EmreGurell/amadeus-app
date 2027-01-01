import { useColorScheme } from 'react-native';
import { SvgXml } from 'react-native-svg';
import { LOGO } from '../logo.ts';
import { tokenHex } from '../theme.ts';

/** The app's mark. `bare`: without its plate, straight on the page. */
export function Mark({ size, bare = false }: { size: number; bare?: boolean }) {
  const scheme = useColorScheme() === 'light' ? 'light' : 'dark';
  const plate = bare ? tokenHex('background', scheme) : scheme === 'light' ? '#14120b' : tokenHex('pickerSelected', scheme);
  return <SvgXml xml={LOGO.replaceAll('#14120b', plate)} width={size} height={size} style={{ borderRadius: bare ? 0 : size * 0.24, overflow: 'hidden' }} />;
}
