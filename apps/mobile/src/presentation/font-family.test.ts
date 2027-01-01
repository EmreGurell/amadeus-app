import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { fontsSettled, sans, sansFamilies } from './font-family.ts';
import { typography } from './theme.ts';

test('every theme weight maps to its own Inter family and never carries fontWeight', () => {
  assert.deepEqual(sans(typography.fontWeight.regular), { fontFamily: 'Inter_400Regular' });
  assert.deepEqual(sans(typography.fontWeight.medium), { fontFamily: 'Inter_500Medium' });
  assert.deepEqual(sans(typography.fontWeight.semibold), { fontFamily: 'Inter_600SemiBold' });
  assert.deepEqual(sans(typography.fontWeight.bold), { fontFamily: 'Inter_700Bold' });
  assert.deepEqual(sans(), { fontFamily: 'Inter_400Regular' });
  assert.deepEqual(Object.keys(sansFamilies).sort(), Object.values(typography.fontWeight).sort());
});

test('fonts are settled on success or error, not while loading', () => {
  assert.equal(fontsSettled(false, null), false);
  assert.equal(fontsSettled(true, null), true);
  assert.equal(fontsSettled(false, new Error('missing asset')), true);
});

function renderGate(useFontsResult: [boolean, Error | null]) {
  const source = readFileSync(new URL('./components/FontGate.tsx', import.meta.url), 'utf8');
  const code = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX } }).outputText;
  const exports: Record<string, any> = {};
  const jsx = (type: any, props: Record<string, any>) => ({ type, props });
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx, Fragment: 'Fragment' },
    '@expo-google-fonts/inter': {
      Inter_400Regular: 1, Inter_500Medium: 2, Inter_600SemiBold: 3, Inter_700Bold: 4,
      useFonts(map: Record<string, number>) {
        assert.deepEqual(Object.keys(map), ['Inter_400Regular', 'Inter_500Medium', 'Inter_600SemiBold', 'Inter_700Bold']);
        return useFontsResult;
      },
    },
    'react-native': { View: 'View' },
    '../font-family.ts': { fontsSettled },
    '../theme.ts': { colors: { background: '#14120b' } },
  };
  runInNewContext(code, { exports, require(id: string) {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return exports.FontGate({ children: 'app' });
}

test('FontGate renders a background placeholder instead of children until Inter is loaded', () => {
  const pending = renderGate([false, null]);
  assert.equal(pending.type, 'View');
  assert.equal(pending.props.style.backgroundColor, '#14120b');
  assert.equal(pending.props.children, undefined);
});

test('FontGate renders children once loaded, and also after a load error', () => {
  for (const result of [[true, null], [false, new Error('boom')]] as [boolean, Error | null][]) {
    const ready = renderGate(result);
    assert.equal(ready.type, 'Fragment');
    assert.equal(ready.props.children, 'app');
  }
});
