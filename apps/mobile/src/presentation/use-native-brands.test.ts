import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test, { afterEach, beforeEach } from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as connection from '../application/connection-key.ts';
import * as brands from '../application/native-brands.ts';

// H3.1d-2 fix 1: a stored native agent chat builds its session only once the server's brand list is in (or failed), or
// after the wait. The hook is rendered with a minimal React stand-in (no native runtime).
function renderHook(apiBrands: () => Promise<string[]>) {
  const source = readFileSync(new URL('./hooks/use-native-brands.ts', import.meta.url), 'utf8');
  const code = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const exports: Record<string, any> = {};
  const state: any[] = [];
  const deps: any[][] = [];
  const cleanups: Array<(() => void) | undefined> = [];
  let cursor = 0;
  const mocks: Record<string, unknown> = {
    react: {
      useState(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = initial;
        return [state[index], (value: any) => { state[index] = value; }];
      },
      useEffect(effect: () => (() => void) | undefined, list: any[]) {
        const index = cursor++;
        if (!deps[index] || list.some((value, i) => !Object.is(value, deps[index]![i]))) {
          cleanups[index]?.();
          deps[index] = list;
          cleanups[index] = effect() ?? undefined;
        }
      },
      useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot(),
    },
    '../../application/connection-key.ts': connection,
    '../../application/native-brands.ts': brands,
    '../container.ts': { container: { providers: { apiBrands } } },
  };
  runInNewContext(code, { exports, setTimeout, clearTimeout, require: (id: string) => {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return (config: { baseUrl: string; deviceToken: string; sessionId: string }, wait: boolean, timeoutMs: number): boolean => {
    cursor = 0;
    return exports.useNativeBrandsSettled(config, wait, timeoutMs);
  };
}

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));
const warn = console.warn;
beforeEach(() => { brands.resetNativeBrands(); console.warn = () => {}; });
afterEach(() => { console.warn = warn; brands.resetNativeBrands(); });

test('a chat that does not need the brand kind is ready at once', () => {
  const render = renderHook(() => new Promise<string[]>(() => {}));
  assert.equal(render(config, false, 1000), true);
});

test('a chat that needs it waits for the server list, then is ready', async () => {
  let release!: (value: string[]) => void;
  const render = renderHook(() => new Promise<string[]>((resolve) => { release = resolve; }));
  assert.equal(render(config, true, 60_000), false);
  release(['openrouter', 'mistral-api']);
  await settle();
  assert.equal(render(config, true, 60_000), true);
  assert.equal(brands.isNativeBrand('mistral-api'), true);
});

test('a failed read, or the wait running out, lets the chat open with the fallback list', async () => {
  const failing = renderHook(async () => { throw new Error('Offline'); });
  assert.equal(failing(config, true, 60_000), false);
  await settle();
  assert.equal(failing(config, true, 60_000), true);

  brands.resetNativeBrands();
  const silent = renderHook(() => new Promise<string[]>(() => {}));
  assert.equal(silent(config, true, 5), false);
  await new Promise((resolve) => setTimeout(resolve, 20));
  assert.equal(silent(config, true, 5), true);
  // Another server waits on its own.
  assert.equal(silent({ ...config, baseUrl: 'https://other.test' }, true, 5), false);
});
