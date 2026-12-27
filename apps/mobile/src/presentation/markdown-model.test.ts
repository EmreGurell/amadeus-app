import assert from 'node:assert/strict';
import test from 'node:test';
import { imagePlaceholder, safeLinkUrl } from './markdown-model.ts';

test('safeLinkUrl allows web and mail addresses only', () => {
  assert.equal(safeLinkUrl('https://example.com/a'), 'https://example.com/a');
  assert.equal(safeLinkUrl(' HTTP://example.com '), 'HTTP://example.com');
  assert.equal(safeLinkUrl('mailto:a@example.com'), 'mailto:a@example.com');
  assert.equal(safeLinkUrl('javascript:alert(1)'), null);
  assert.equal(safeLinkUrl('file:///etc/hosts'), null);
  assert.equal(safeLinkUrl('amadeus://pairing'), null);
  assert.equal(safeLinkUrl('/relative'), null);
});

test('imagePlaceholder names the image without loading it', () => {
  assert.equal(imagePlaceholder(' Şema '), 'Görsel: Şema');
  assert.equal(imagePlaceholder(undefined), 'Görsel');
});
