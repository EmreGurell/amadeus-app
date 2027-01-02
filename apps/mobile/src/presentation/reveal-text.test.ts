import assert from 'node:assert/strict';
import test from 'node:test';
import { nextReveal, revealedText, revealStep } from './reveal-text.ts';

test('a block is written out by whole words, a long one in bounded time', () => {
  assert.equal(nextReveal('Merhaba dünya, nasılsın', 0, 1), 7);
  assert.equal(nextReveal('Merhaba dünya, nasılsın', 7, 1), 14);
  assert.equal(nextReveal('Merhaba', 7, 1), 7);
  for (const text of ['kısa bir yanıt', 'uzun bir yanıt '.repeat(2000)]) {
    let shown = 0, ticks = 0;
    const step = revealStep(text.length);
    while (shown < text.length) { shown = nextReveal(text, shown, step); ticks += 1; }
    assert.ok(ticks <= 71, String(ticks));
  }
});

test('half-written marks never show: bold and code are closed, a link waits until it is whole', () => {
  const at = (text: string, part: string) => revealedText(text, part.length);
  assert.equal(at('Bu **çok önemli** bir şey', 'Bu **çok'), 'Bu **çok**');
  assert.equal(at('Bu **çok önemli** bir şey', 'Bu **'), 'Bu ');
  assert.equal(at('Aç `npm test` ile', 'Aç `npm'), 'Aç `npm`');
  assert.equal(at('Bak [şu kılavuza](https://a.b) lütfen', 'Bak [şu'), 'Bak ');
  assert.equal(at('Bak [şu kılavuza](https://a.b) lütfen', 'Bak [şu kılavuza](https://a.b)'), 'Bak [şu kılavuza](https://a.b)');
  assert.equal(at('```ts\nconst a = `x y`;\n```\nbitti', '```ts\nconst a = `x'), '```ts\nconst a = `x');
  assert.equal(at('- [ ] iş var', '- [ ]'), '- [ ]');
  assert.equal(revealedText('tamam **', 99), 'tamam **');
});
