import assert from 'node:assert/strict';
import { existsSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { iconGlyphs } from './icon-glyphs.ts';
import { drawerItems, icons, newChatItem, openTab, screenTitles, settingsItem, tabItems, tabOf } from './navigation.ts';

test('the bottom menu has the four places and the side menu the rest; new chat and settings sit outside both', () => {
  assert.deepEqual(tabItems.map((item) => item.href), ['/', '/projeler', '/ajanlar', '/otomasyonlar']);
  assert.deepEqual(drawerItems.map(({ title, href }) => ({ title, href })), [
    { title: 'Odalar', href: '/odalar' },
    { title: 'Notlar', href: '/notlar' },
    { title: 'Bellek', href: '/bellek' },
  ]);
  assert.equal(newChatItem.href, '/');
  assert.equal(settingsItem.href, '/ayarlar');
  const all = [...tabItems, ...drawerItems, settingsItem];
  assert.equal(new Set(all.map((item) => item.name)).size, all.length);
  assert.equal(screenTitles['/ayarlar'], 'Ayarlar');
});

test('every destination has a route file and every icon is one the Icon component draws', () => {
  const known = (name: string) => Object.hasOwn(iconGlyphs, name);

  for (const item of [...tabItems, ...drawerItems, settingsItem]) {
    assert.ok(known(item.icon), `icon: ${item.icon}`);
    assert.ok(existsSync(new URL(`../../app/(app)/${item.name}.tsx`, import.meta.url)), `Route: ${item.name}`);
  }
  for (const icon of [...Object.values(icons), 'CircleAlert']) assert.ok(known(icon), `icon: ${icon}`);
});

test('a chat belongs to the first place; pages behind a row belong to none', () => {
  assert.equal(tabOf('/'), 'index');
  assert.equal(tabOf('/sohbet/7'), 'index');
  assert.equal(tabOf('/projeler'), 'projeler');
  assert.equal(tabOf('/ayarlar'), null);
});

test('the other places open over the chat and take each other\'s spot, so the chat behind keeps its draft', () => {
  const [chat, projects, agents] = tabItems;
  assert.deepEqual(openTab(projects, '/sohbet/7', 1), { how: 'push', href: '/projeler' });
  assert.deepEqual(openTab(agents, '/projeler', 1), { how: 'replace', href: '/ajanlar' });
  assert.equal(openTab(agents, '/ajanlar', 1), null);
  assert.deepEqual(openTab(chat, '/ajanlar', 1), { how: 'dismissTo', href: '/' });
  assert.deepEqual(openTab(chat, '/', 5), { how: 'replace', href: '/?fresh=5' });
});
