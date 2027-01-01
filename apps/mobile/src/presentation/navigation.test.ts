import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { iconGlyphs } from './icon-glyphs.ts';
import { drawerItems, icons, newChatItem, screenTitles, settingsItem } from './navigation.ts';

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

test('every destination has a route file and every icon is one the Icon component draws', () => {
  const known = (name: string) => Object.hasOwn(iconGlyphs, name);

  for (const item of [newChatItem, ...drawerItems, settingsItem]) {
    assert.ok(known(item.icon), `icon: ${item.icon}`);
    assert.ok(existsSync(new URL(`../../app/(app)/${item.name}.tsx`, import.meta.url)), `Route: ${item.name}`);
  }
  for (const icon of [...Object.values(icons), 'CircleAlert']) assert.ok(known(icon), `icon: ${icon}`);
});

test('the tab bar is gone', () => {
  assert.equal(existsSync(new URL('../../app/(tabs)', import.meta.url)), false);
});
