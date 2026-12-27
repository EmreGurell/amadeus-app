import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpMemoryRepository, createHttpNotesRepository } from './http-notes-repository.ts';

const config = { baseUrl: 'https://example.test/', deviceToken: 'tok', sessionId: 's' };
function answering(body: unknown, status = 200) {
  const urls: string[] = [];
  const fetcher = (async (url: string, init: RequestInit) => {
    urls.push(`${init.method} ${url}`);
    assert.equal((init.headers as Record<string, string>).Authorization, 'Bearer tok');
    return Response.json(body, { status });
  }) as unknown as typeof fetch;
  return { urls, fetcher };
}

test('a folder lists folders and notes; rows without a path are left out', async () => {
  const { urls, fetcher } = answering({ entries: [
    { path: 'Ev/Bahçe', name: 'Bahçe', type: 'folder', notes: 3 }, { path: 'Ev/Çok', name: 'Çok', type: 'folder', notes: 500, notes_capped: true },
    { path: 'Ev/Gül.md', name: 'Gül.md', type: 'note' }, { name: 'yolsuz' }, null,
  ] });
  assert.deepEqual(await createHttpNotesRepository(fetcher).browse(config, 'Ev'), [
    { path: 'Ev/Bahçe', name: 'Bahçe', folder: true, notes: 3 }, { path: 'Ev/Çok', name: 'Çok', folder: true }, { path: 'Ev/Gül.md', name: 'Gül', folder: false },
  ]);
  assert.deepEqual(urls, ['GET https://example.test/gateway/v1/vault/browse?path=Ev']);
  assert.deepEqual(await createHttpNotesRepository(answering({ entries: null }).fetcher).browse(config, ''), []);
});

test('search, read and links name the note in the query', async () => {
  const search = answering({ hits: [{ path: 'Ev/Gül.md', snippet: 'kırmızı', score: 1 }] });
  assert.deepEqual(await createHttpNotesRepository(search.fetcher).search(config, 'gül & su'), [{ path: 'Ev/Gül.md', title: 'Gül', snippet: 'kırmızı' }]);
  assert.equal(search.urls[0], `GET https://example.test/gateway/v1/notes/search?q=${encodeURIComponent('gül & su')}`);
  const read = answering({ path: 'a.md', content: 'x', digest: 'd' });
  assert.deepEqual(await createHttpNotesRepository(read.fetcher).read(config, 'a.md'), { path: 'a.md', content: 'x' });
  await assert.rejects(createHttpNotesRepository(answering({}).fetcher).read(config, 'a.md'));
  const links = answering({ links: [{ target: 'Gül', path: 'Ev/Gül.md' }, { target: 'Yok', path: '' }], backlinks: [] });
  assert.deepEqual(await createHttpNotesRepository(links.fetcher).links(config, 'a.md'), [{ target: 'Gül', path: 'Ev/Gül.md' }]);
});

test('memory files keep their layer; an unknown layer is left out and a refusal carries its status', async () => {
  const { fetcher } = answering({ files: [
    { layer: 'shared', file: 'USER', text: 'a', budget: 1 }, { layer: 'agent', id: 'b', name: 'Bot', file: 'MEMORY', text: 'c' }, { layer: 'yeni', file: 'MEMORY', text: 'd' },
  ] });
  assert.deepEqual(await createHttpMemoryRepository(fetcher).list(config), [
    { layer: 'shared', id: '', name: '', file: 'USER', text: 'a' }, { layer: 'agent', id: 'b', name: 'Bot', file: 'MEMORY', text: 'c' },
  ]);
  await assert.rejects(createHttpMemoryRepository(answering({ message: 'kapalı' }, 403).fetcher).list(config), { status: 403 });
});
