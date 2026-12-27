import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { colors, colorScheme, radius, spacing, typography } from './theme.ts';

const desktopTokens = {
  background: 'workspace-background',
  foreground: 'foreground',
  card: 'card',
  // :root popover is translucent oklch glass; Classic overrides it with opaque hex (index.css:232).
  popover: 'popover',
  primary: 'primary',
  primaryForeground: 'primary-foreground',
  secondary: 'secondary',
  secondaryForeground: 'secondary-foreground',
  muted: 'muted',
  mutedForeground: 'muted-foreground',
  accent: 'accent',
  destructive: 'destructive',
  border: 'border',
  input: 'input',
  ring: 'ring',
  surface: 'surface',
  surfaceRaised: 'surface-raised',
  composerSurface: 'composer-surface',
  pickerBorder: 'picker-border',
  pickerInput: 'picker-input',
  pickerSelected: 'picker-selected',
  pickerChip: 'picker-chip',
  panelBorder: 'panel-border',
  textDim: 'text-dim',
  success: 'success',
  error: 'error',
  warning: 'warning',
  errorSoft: 'error-soft',
  avatar: 'avatar',
  brandOpenrouter: 'brand-openrouter',
  composerInk: 'composer-ink',
  sidebarBorder: 'sidebar-border',
} as const satisfies Partial<Record<keyof typeof colors, string>>;

const desktopCssPath = '../../../dashboard-v2/src/index.css';

// First `selector { ... }` block body; fails loudly when the block is missing.
function cssBlock(css: string, selector: string): string {
  const start = css.indexOf(`${selector} {`);
  assert.ok(start >= 0, `desktop CSS block not found: ${selector}`);
  const end = css.indexOf('}', start);
  assert.ok(end > start, `desktop CSS block is not closed: ${selector}`);
  return css.slice(start, end);
}

function cssVars(block: string, valuePattern: string): Map<string, string> {
  return new Map(Array.from(block.matchAll(new RegExp(`--([\\w-]+):\\s*(${valuePattern})\\s*;`, 'gi')),
    (match): [string, string] => [match[1]!, match[2]!]));
}

const classicSelector = 'html[data-theme-preset="classic"]';

test('mobile colors match desktop Classic theme over dark :root hex tokens', () => {
  const css = readFileSync(new URL(desktopCssPath, import.meta.url), 'utf8');
  const root = cssVars(cssBlock(css, ':root'), '#[\\da-f]{6}');
  const classic = cssVars(cssBlock(css, classicSelector), '#[\\da-f]{6}');
  // Classic's own hex overrides must exist, otherwise the "Classic wins" rule below silently degrades to :root.
  for (const variable of ['workspace-background', 'popover']) {
    assert.ok(classic.has(variable), `${classicSelector} --${variable} must be a six-digit hex color`);
  }

  for (const key of Object.keys(desktopTokens) as (keyof typeof desktopTokens)[]) {
    const variable = desktopTokens[key];
    const expected = classic.get(variable) ?? root.get(variable);
    assert.ok(expected, `--${variable} must be a six-digit hex color in ${classicSelector} or :root`);
    assert.equal(colors[key], expected, `${key} must match --${variable}`);
  }
});

test('scrim and sidebar heading match desktop tokens', () => {
  const css = readFileSync(new URL(desktopCssPath, import.meta.url), 'utf8');
  const strip = (value: string) => value.replace(/\s+/g, '');
  const scrim = cssVars(cssBlock(css, ':root'), 'rgba?\\([^)]*\\)').get('overlay-scrim');
  assert.ok(scrim, ':root --overlay-scrim must be an rgba() color');
  assert.equal(strip(colors.scrim), strip(scrim), 'scrim must match --overlay-scrim');
  const heading = cssVars(cssBlock(css, '.sidebar-scroll-content'), '#[\\da-f]{6}').get('muted-foreground');
  assert.ok(heading, '.sidebar-scroll-content --muted-foreground must be a six-digit hex color');
  assert.equal(colors.sidebarHeading, heading, 'sidebarHeading must match .sidebar-scroll-content --muted-foreground');
});

test('css block helper fails loudly on missing blocks and variables', () => {
  assert.throws(() => cssBlock('a { }', ':root'), /block not found/);
  assert.throws(() => cssBlock(':root { --a: #fff', ':root'), /not closed/);
  assert.equal(cssVars(':root { --a: #AABBCC; --b: rgb(1 2 3); }', '#[\\da-f]{6}').get('b'), undefined);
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

  for (const key of Object.keys(aliases) as (keyof typeof aliases)[]) {
    assert.equal(colors[key], colors[aliases[key]], key);
  }
});

test('dark mobile theme exposes the agreed radius, spacing and typography scales', () => {
  assert.equal(colorScheme, 'dark');
  assert.deepEqual(radius, { sm: 6, md: 8, lg: 10, xl: 14, '2xl': 18 });
  assert.deepEqual(Object.values(spacing), [4, 8, 12, 16, 20, 24, 32]);
  assert.deepEqual(typography.fontSize, { xs: 11, sm: 12, base: 14, md: 15, lg: 17, xl: 20 });
  assert.deepEqual(typography.fontWeight, { regular: '400', medium: '500', semibold: '600' });
  for (const key of Object.keys(typography.fontSize) as (keyof typeof typography.fontSize)[]) {
    assert.ok(typography.lineHeight[key] >= typography.fontSize[key], `${key} line height`);
  }
});

const sidebarSourcePath = '../../../dashboard-v2/src/components/app/app-sidebar.tsx';
const sidebarCssPath = '../../../dashboard-v2/src/index.css';

// Resolve source declarations, including variables outside :root; this is not a CSS cascade evaluator.
function sidebarClassHex(source: string, css: string, pattern: RegExp): string {
  const context = `${sidebarSourcePath} pattern ${pattern}; CSS ${sidebarCssPath}`;
  const className = source.match(pattern)?.[1];
  assert.ok(className, `Sidebar class not found: ${context}`);
  const parsed = /^(?:bg|text)-(?:\[var\((--[\w-]+)\)\]|\[(#[\da-f]{6})\]|([\w-]+))$/i.exec(className);
  assert.ok(parsed, `Unsupported sidebar color class "${className}": ${context}`);
  if (parsed[2]) return parsed[2].toLowerCase();

  let token = parsed[1] ?? `--color-${parsed[3]}`;
  const visited = new Set<string>();
  for (let depth = 0; depth < 8; depth += 1) {
    assert.ok(!visited.has(token), `CSS variable cycle at ${token} for ${className}: ${context}`);
    visited.add(token);
    const value = css.match(new RegExp(`(?:^|[;{\\s])${token}\\s*:\\s*([^;{}]+);`))?.[1]?.trim();
    assert.ok(value, `CSS token ${token} not found for ${className}: ${context}`);
    if (/^#[\da-f]{6}$/i.test(value)) return value.toLowerCase();
    const next = /^var\((--[\w-]+)\)$/.exec(value)?.[1];
    assert.ok(next, `Cannot resolve ${token} value "${value}" to #rrggbb for ${className}: ${context}`);
    token = next;
  }
  assert.fail(`CSS variable depth limit (8) exceeded at ${token} for ${className}: ${context}`);
}

test('sidebar tokens match desktop classes and CSS variables', () => {
  const source = readFileSync(new URL(sidebarSourcePath, import.meta.url), 'utf8');
  const css = readFileSync(new URL(sidebarCssPath, import.meta.url), 'utf8');
  assert.equal(colors.sidebarActive, sidebarClassHex(source, css, /data-\[active=true\]:(bg-(?:\[[^\s"]+\]|[\w-]+))/),
    'sidebarActive must match the desktop active navigation row color');
  assert.equal(colors.unread, sidebarClassHex(source, css, /aria-label=\{t\("Okunmamış yanıt"\)\}[^>]*\s(bg-\[var\(--[\w-]+\)\])/),
    'unread must match the desktop unread marker color');
  assert.equal(colors.sidebarThreadRest, sidebarClassHex(source, css, /(text-\[var\(--sidebar-thread-rest\)\])/),
    'sidebarThreadRest must match the desktop resting chat/group title color');
  assert.equal(colors.sidebarNavRest, sidebarClassHex(source, css, /(text-\[var\(--sidebar-nav-rest\)\])/),
    'sidebarNavRest must match the desktop resting project title color');
  assert.ok(css.includes('--sidebar: rgb(20 20 21 / var(--sidebar-alpha))') && colors.sidebar === '#141415',
    'sidebar must retain the desktop Classic opaque base color (#141415)');
});

test('sidebar color resolver supports literal hex and variable chains', () => {
  assert.equal(sidebarClassHex('bg-[#A9AAB1]', '', /(bg-\[#[\da-f]{6}\])/i), '#a9aab1');
  assert.equal(sidebarClassHex('text-[var(--first)]', '--first: var(--second); --second: #96969a;',
    /(text-\[var\(--first\)\])/), '#96969a');
});

test('sidebar color resolver throws on missing classes, tokens and unresolved hex', () => {
  assert.throws(() => sidebarClassHex('', '', /(bg-missing)/),
    /Sidebar class not found: .*app-sidebar\.tsx pattern .*bg-missing.*index\.css/);
  assert.throws(() => sidebarClassHex('bg-missing', '', /(bg-missing)/),
    /CSS token --color-missing not found.*index\.css/);
  assert.throws(() => sidebarClassHex('bg-surface', '--color-surface: rgb(1 2 3);', /(bg-surface)/),
    /Cannot resolve --color-surface.*to #rrggbb/);
  assert.throws(() => sidebarClassHex('bg-surface', '--color-surface: var(--loop); --loop: var(--color-surface);', /(bg-surface)/),
    /CSS variable cycle/);
  const deep = Array.from({ length: 9 }, (_, i) => `--step-${i}: var(--step-${i + 1});`).join(' ');
  assert.throws(() => sidebarClassHex('bg-[var(--step-0)]', deep, /(bg-\[var\(--step-0\)\])/),
    /CSS variable depth limit/);
});
