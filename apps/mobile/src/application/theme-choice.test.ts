import assert from 'node:assert/strict';
import test from 'node:test';
import { createThemeChoice } from './theme-choice.ts';

function setup(stored: string | null, fail = false) {
  const saved = new Map<string, string>(stored === null ? [] : [['amadeus.theme', stored]]);
  const applied: string[] = [];
  const storage = {
    get: async (key: string) => { if (fail) throw new Error('disk'); return saved.get(key) ?? null; },
    set: async (key: string, value: string) => { if (fail) throw new Error('disk'); saved.set(key, value); },
    remove: async (key: string) => { saved.delete(key); },
  };
  return { theme: createThemeChoice({ storage, apply: (choice) => applied.push(choice) }), applied, saved };
}

test('the black theme is used when nothing, an unknown value or an error comes back', async () => {
  for (const [stored, fail] of [[null, false], ['purple', false], ['light', true]] as const) {
    const { theme, applied } = setup(stored, fail);
    await theme.load();
    assert.equal(theme.get(), 'dark');
    assert.deepEqual(applied, ['dark']);
  }
});

test('a stored choice is applied once per start', async () => {
  const { theme, applied } = setup('light');
  await Promise.all([theme.load(), theme.load()]);
  assert.equal(theme.get(), 'light');
  assert.deepEqual(applied, ['light']);
});

test('picking applies, tells listeners and is kept; a failed write does not throw', async () => {
  const { theme, applied, saved } = setup(null);
  let told = 0;
  const off = theme.subscribe(() => { told += 1; });
  theme.set('system');
  off();
  theme.set('light');
  await Promise.resolve();
  assert.equal(told, 1);
  assert.deepEqual(applied, ['system', 'light']);
  assert.equal(saved.get('amadeus.theme'), 'light');
  setup(null, true).theme.set('light');
});

test('a choice made while the stored one is still read wins', async () => {
  const { theme } = setup('dark');
  const loading = theme.load();
  theme.set('light');
  await loading;
  assert.equal(theme.get(), 'light');
});
