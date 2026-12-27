import assert from 'node:assert/strict';
import test from 'node:test';
import { chatHrefFromData } from './notification-payload.ts';

test('a chat link of this app is accepted', () => {
  assert.equal(chatHrefFromData({ href: '/sohbet/7', kind: 'approval_request' }), '/sohbet/7');
  assert.equal(chatHrefFromData({ href: '/sohbet/123456' }), '/sohbet/123456');
});

test('anything else is ignored: other paths, other hosts, schemes, traversal, junk', () => {
  for (const href of [
    '//evil.example/sohbet/1', 'https://evil.example/sohbet/1', 'amadeus://sohbet/1', '/sohbet/', '/sohbet/0', '/sohbet/01',
    '/sohbet/7/../ayarlar', '/sohbet/7?x=1', '/sohbet/7#a', '/ayarlar', '/pairing', 'sohbet/7', '/sohbet/abc',
    '/sohbet/1234567890123456789', ' /sohbet/7', '/sohbet/7\n', '', 7, null, { toString: () => '/sohbet/7' }, ['/sohbet/7'],
  ]) assert.equal(chatHrefFromData({ href }), null, JSON.stringify(href));
  for (const data of [undefined, null, 'x', 5, [], {}, { href: undefined }]) assert.equal(chatHrefFromData(data), null);
});
