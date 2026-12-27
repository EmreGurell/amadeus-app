import assert from 'node:assert/strict';
import { existsSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import test from 'node:test';
import { URL } from 'node:url';
import { drawerItems, icons, newChatItem, screenTitles, settingsItem } from './navigation.ts';

const require = createRequire(import.meta.url);

test('drawer rows are agents, automations, rooms, notes and memory; new chat and settings sit outside the list', () => {
  assert.deepEqual(drawerItems.map(({ title, href }) => ({ title, href })), [
    { title: 'Ajanlar', href: '/ajanlar' },
    { title: 'Otomasyonlar', href: '/otomasyonlar' },
    { title: 'Odalar', href: '/odalar' },
    { title: 'Notlar', href: '/notlar' },
    { title: 'Bellek', href: '/bellek' },
  ]);
  assert.equal(newChatItem.href, '/');
  assert.equal(settingsItem.href, '/ayarlar');
  const all = [newChatItem, ...drawerItems, settingsItem];
  assert.equal(new Set(all.map((item) => item.name)).size, all.length);
  assert.equal(screenTitles['/ayarlar'], 'Ayarlar');
});

test('every destination has a route file and every icon is a lucide icon the Icon component carries', () => {
  const lucide = readFileSync(require.resolve('lucide-react-native'), 'utf8');
  const table = /iconSet = (\{[^}]*\})/.exec(readFileSync(new URL('./components/Icon.tsx', import.meta.url), 'utf8'))![1]!;
  const carried = new Set(table.match(/[A-Z][A-Za-z0-9]*/g));
  const known = (name: string) => lucide.includes(`exports.${name} =`) && carried.has(name);

  for (const item of [newChatItem, ...drawerItems, settingsItem]) {
    assert.ok(known(item.icon), `lucide icon: ${item.icon}`);
    assert.ok(existsSync(new URL(`../../app/(app)/${item.name}.tsx`, import.meta.url)), `Route: ${item.name}`);
  }
  for (const icon of [...Object.values(icons), 'CircleAlert']) assert.ok(known(icon), `lucide icon: ${icon}`);
});

test('the tab bar is gone', () => {
  assert.equal(existsSync(new URL('../../app/(tabs)', import.meta.url)), false);
});
