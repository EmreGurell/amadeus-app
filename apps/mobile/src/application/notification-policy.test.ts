import assert from 'node:assert/strict';
import test from 'node:test';
import { notificationFor } from './notification-policy.ts';

test('an approval request, a finished reply and a terminal error notify; other events do not', () => {
  assert.deepEqual(notificationFor({ type: 'approval_request' }), { title: 'İzin gerekiyor', body: 'Bir sohbette bir araç onayını bekliyor' });
  assert.deepEqual(notificationFor({ type: 'done' }), { title: 'Yanıt hazır', body: 'Bir sohbette yanıt tamamlandı' });
  assert.deepEqual(notificationFor({ type: 'error', terminal: true }), { title: 'Sohbet durdu', body: 'Bir sohbet yanıt vermeyi bıraktı' });
  assert.equal(notificationFor({ type: 'error' }), null);
  assert.equal(notificationFor({ type: 'text' }), null);
});

// A chat title is the first message cut to 120 characters, so it can hold a command, a path or a secret.
test('the text is the same whatever the chat is called or the event carries', () => {
  const plain = notificationFor({ type: 'approval_request' });
  const withContent = { type: 'approval_request', summary: 'rm -rf /secret', input: { command: 'cat .env' }, title: 'API_KEY=sk-live-123 /Users/x/.ssh/id_rsa' };
  assert.deepEqual(notificationFor(withContent), plain);
  const finished = { type: 'done', title: 'sk-live-123' };
  assert.doesNotMatch(JSON.stringify([plain, notificationFor(finished)]), /sk-|\.env|\/Users|secret|API_KEY/);
});

// H7.3a-2: the notice's own words are in the chat; a lock screen gets the fixed line only.
test('a notice from the model (NotifyUser) is announced with a fixed text, never its own', () => {
  const fixed = { title: 'Haber var', body: 'Bir iş sana haber verdi' };
  assert.deepEqual(notificationFor({ type: 'user_notice' }), fixed);
  const withContent = { type: 'user_notice', id: 'ntc_1', title: 'gizli başlık', message: 'gizli metin', kind: 'question', terminal: true };
  assert.deepEqual(notificationFor(withContent), fixed);
});

// H7.3c-2: the same for files handed to the person: neither a file's name nor the caption.
test('files from the model (SendFileToUser) are announced with a fixed text', () => {
  const fixed = { title: 'Haber var', body: 'Bir dosya gönderildi' };
  assert.deepEqual(notificationFor({ type: 'user_file' }), fixed);
  const withContent = { type: 'user_file', id: 'fil_1', caption: 'gizli not', files: [{ name: 'gizli.pdf' }], kind: 'question' };
  assert.deepEqual(notificationFor(withContent), fixed);
});

// H7.3d-2: and for a page it shows: never the page's title.
test('a page from the model (Artifact) is announced with a fixed text', () => {
  const fixed = { title: 'Haber var', body: 'Bir sayfa hazırlandı' };
  assert.deepEqual(notificationFor({ type: 'user_artifact' }), fixed);
  const withContent = { type: 'user_artifact', id: 'uar_1', title: 'gizli başlık', attachment_id: 'a1', kind: 'question' };
  assert.deepEqual(notificationFor(withContent), fixed);
});

test('a question the model asks gets its own fixed text', () => {
  assert.deepEqual(notificationFor({ type: 'approval_request', kind: 'question' }), { title: 'Soru var', body: 'Bir sohbette model cevabını bekliyor' });
  assert.equal(notificationFor({ type: 'approval_request' })?.title, 'İzin gerekiyor');
});
