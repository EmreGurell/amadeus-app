import assert from 'node:assert/strict';
import test from 'node:test';
import { linkedNote, memoryTitle, NOTE_SHOWN_MAX, readFailure, shownNote } from './notes-model.ts';

test('a long note is cut at a line, a short one is whole', () => {
  assert.deepEqual(shownNote('---\na: 1\n---\nmetin'), { markdown: 'metin', cut: false });
  const long = shownNote(`${'satır\n'.repeat(NOTE_SHOWN_MAX / 5)}`);
  assert.equal(long.cut, true);
  assert.ok(long.markdown.length <= NOTE_SHOWN_MAX && long.markdown.endsWith('satır'));
  assert.ok(shownNote('x'.repeat(NOTE_SHOWN_MAX + 1)).markdown.length <= NOTE_SHOWN_MAX);
});

test('a [[link]] opens the note it names; other links are not taken', () => {
  const links = [{ target: 'Gül (1)', path: 'Ev/Gül (1).md' }];
  assert.equal(linkedNote(`#not/${encodeURIComponent('Gül (1)')}`, links), 'Ev/Gül (1).md');
  assert.equal(linkedNote('#not/Yok', links), '');
  assert.equal(linkedNote('#not/%E0%A4%A', links), '');
  assert.equal(linkedNote('https://example.test', links), null);
});

test('each memory says whose it is, and a refusal says why nothing is shown', () => {
  const file = { id: '', name: '', file: 'MEMORY', text: 'x' } as const;
  assert.equal(memoryTitle({ ...file, layer: 'shared', file: 'USER' }, []), 'Senin hakkında');
  assert.equal(memoryTitle({ ...file, layer: 'shared' }, []), 'Bütün botlar');
  assert.equal(memoryTitle({ ...file, layer: 'agent', id: 'b', name: 'Bot' }, []), 'Bot');
  assert.equal(memoryTitle({ ...file, layer: 'project', id: '4' }, [{ id: 4, name: 'Ev' }]), 'Ev');
  assert.equal(memoryTitle({ ...file, layer: 'project', id: '5' }, []), 'Proje 5');
  assert.match(readFailure({ status: 403 }, 'notlar'), /açık değil/);
  assert.match(readFailure({ status: 503 }, 'notlar'), /bulunamadı/);
  assert.match(readFailure(new Error('ağ'), 'bellek'), /yüklenemedi/);
});
