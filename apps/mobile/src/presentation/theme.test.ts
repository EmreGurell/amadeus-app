import assert from 'node:assert/strict';
import { readdirSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { dynamicColor, resolveColor } from './dynamic-color.ts';
import { colors, faded, radius, spacing, tokenHex, typography, withAlpha, type ColorScheme, type ColorToken } from './theme.ts';

const TOKENS = Object.keys(colors).filter((name) => { try { return Boolean(tokenHex(name as ColorToken, 'dark')); } catch { return false; } }) as ColorToken[];
const SCHEMES: ColorScheme[] = ['dark', 'light'];
const channels = (hex: string) => [1, 3, 5].map((at) => parseInt(hex.slice(at, at + 2), 16) / 255);
function contrast(a: string, b: string): number {
  const light = (hex: string) => channels(hex).map((c) => c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4)
    .reduce((sum, c, at) => sum + c * [0.2126, 0.7152, 0.0722][at]!, 0);
  const [high, low] = [light(a), light(b)].sort((x, y) => y - x) as [number, number];
  return (high + 0.05) / (low + 0.05);
}

test('every token is a six-digit colour in both themes; the page is pure black and white', () => {
  assert.ok(TOKENS.length > 30);
  for (const token of TOKENS) for (const scheme of SCHEMES) assert.match(tokenHex(token, scheme), /^#[0-9a-f]{6}$/, `${token} ${scheme}`);
  assert.equal(tokenHex('background', 'dark'), '#000000');
  assert.equal(tokenHex('background', 'light'), '#ffffff');
});

test('no accent colour: only errors and a provider mark are not grey', () => {
  const coloured = TOKENS.filter((token) => SCHEMES.some((scheme) => new Set(channels(tokenHex(token, scheme))).size > 1));
  assert.deepEqual(coloured.sort(), ['brandOpenrouter', 'destructive', 'error', 'errorSoft']);
});

test('text is readable on every surface it is put on, in both themes', () => {
  const pairs: [ColorToken, ColorToken][] = [
    ['foreground', 'background'], ['foreground', 'card'], ['foreground', 'surface'], ['foreground', 'pickerSelected'], ['foreground', 'avatar'],
    ['mutedForeground', 'background'], ['mutedForeground', 'card'], ['mutedForeground', 'surface'],
    ['textDim', 'background'], ['error', 'background'], ['error', 'card'], ['primaryForeground', 'primary'], ['composerInk', 'primary'],
  ];
  for (const [ink, paper] of pairs) for (const scheme of SCHEMES) {
    const ratio = contrast(tokenHex(ink, scheme), tokenHex(paper, scheme));
    assert.ok(ratio >= 4.5, `${ink} on ${paper}, ${scheme}: ${ratio.toFixed(2)}`);
  }
});

test('faded gives a see-through token; outside iOS a colour is its black-theme string', () => {
  assert.equal(withAlpha('#ff5c5c', 0.2), 'rgba(255,92,92,0.2)');
  assert.equal(faded('input', 0.3), withAlpha(tokenHex('input', 'dark'), 0.3));
  assert.equal(dynamicColor('#000000', '#ffffff'), '#000000');
  assert.equal(colors.background, '#000000');
});

test('resolveColor takes the side of the theme from an iOS colour and leaves a string alone', () => {
  const ios = { dynamic: { dark: '#000000', light: '#ffffff' } } as unknown as string;
  assert.equal(resolveColor(ios, 'light'), '#ffffff');
  assert.equal(resolveColor(ios, 'dark'), '#000000');
  assert.equal(resolveColor('#123456', 'light'), '#123456');
});

// On iOS a token is an object, so gluing an alpha to it ("#rrggbb" + "99") would give "[object Object]99".
test('no screen glues text to a colour token', () => {
  for (const folder of ['./', './components/', './components/sidebar/', '../../app/(app)/', '../../app/']) {
    const at = new URL(folder, import.meta.url);
    for (const file of readdirSync(at).filter((name) => /\.tsx?$/.test(name) && !name.endsWith('.test.ts'))) {
      assert.doesNotMatch(readFileSync(new URL(file, at), 'utf8'), /\$\{colors\.|colors\.\w+ ?\+ ?['"`]/, folder + file);
    }
  }
});

test('legacy color keys keep their semantic palette aliases', () => {
  const aliases = {
    textPrimary: 'foreground', textSecondary: 'mutedForeground', textMuted: 'mutedForeground',
    label: 'mutedForeground', eyebrow: 'mutedForeground',
    inputBackground: 'pickerInput', inputBorder: 'pickerBorder', placeholder: 'textDim',
    buttonBackground: 'primary', buttonText: 'primaryForeground',
    borderMuted: 'panelBorder', divider: 'border',
    statusOffline: 'error', statusOnline: 'success', statusRunning: 'warning',
    statusDone: 'success', statusError: 'error', statusPaused: 'mutedForeground', statusPending: 'textDim',
  } as const satisfies Partial<Record<keyof typeof colors, keyof typeof colors>>;
  for (const key of Object.keys(aliases) as (keyof typeof aliases)[]) assert.equal(colors[key], colors[aliases[key]], key);
});

test('the radius, spacing and typography scales', () => {
  assert.deepEqual(radius, { sm: 8, md: 10, lg: 16, xl: 20, '2xl': 24 });
  assert.deepEqual(Object.values(spacing), [4, 8, 12, 16, 20, 24, 32]);
  assert.deepEqual(typography.fontSize, { xs: 13, sm: 15, base: 17, md: 17, lg: 20, xl: 28 });
  assert.deepEqual(typography.fontWeight, { regular: '400', medium: '500', semibold: '600', bold: '700' });
  for (const key of Object.keys(typography.fontSize) as (keyof typeof typography.fontSize)[]) {
    assert.ok(typography.lineHeight[key] >= typography.fontSize[key], `${key} line height`);
  }
});
