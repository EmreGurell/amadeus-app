import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { PORTRAIT_NAMES, PORTRAIT_OF, portraitOf } from './bot-portrait-model.ts';

const at = (path: string) => new URL(path, import.meta.url);

test('the portraits and who has which are the desktop\'s', () => {
  const desktop = readFileSync(at('../../../dashboard-v2/src/lib/bot-portraits.ts'), 'utf8');
  const table = desktop.slice(desktop.indexOf('PORTRAIT_OF'), desktop.indexOf('};', desktop.indexOf('PORTRAIT_OF')));
  const pairs = [...table.matchAll(/"?([\w-]+)"?: "(\w+)"/gu)].map(([, id, name]) => [id, name]);
  assert.deepEqual(Object.fromEntries(pairs), PORTRAIT_OF);
  for (const name of PORTRAIT_NAMES) {
    assert.ok(existsSync(at(`../../assets/bots/${name}.webp`)), name);
    assert.deepEqual(readFileSync(at(`../../assets/bots/${name}.webp`)), readFileSync(at(`../../../dashboard-v2/src/assets/bots/${name}.webp`)), name);
  }
});

test('a numbered copy has its template\'s portrait, an unknown bot the star', () => {
  assert.equal(portraitOf('Coder-2'), 'yazilimci');
  assert.equal(portraitOf('cok-ozel'), 'yildiz');
  assert.equal(portraitOf('constructor'), 'yildiz');
});
