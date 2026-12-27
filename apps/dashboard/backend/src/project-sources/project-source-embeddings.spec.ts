import { BadRequestException, ConflictException, Logger } from '@nestjs/common';
import Database from 'better-sqlite3';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { createDb, type DrizzleDb } from '../db/client';
import { chatProjects, projectSourceChunks, projectSources } from '../db/schema';
import { decodeVector, encodeVector } from './embedding-vector';
import { fuseRanks } from './hybrid-search';
import { ProjectSourceEmbeddingsController } from './project-source-embeddings.controller';
import { ProjectSourceEmbeddingsService } from './project-source-embeddings.service';
import { ProjectSourcesController } from './project-sources.controller';
import { ProjectSourcesService, type ProjectSourceSearchResult } from './project-sources.service';
import type { EventsService } from '../events/events.service';
import type { UrlFetcher } from './url-fetch';

const MODEL = 'ollama:local:bge-m3';

describe('project source embeddings and hybrid search', () => {
  let db: DrizzleDb;
  let embeddings: ProjectSourceEmbeddingsService;
  let sources: ProjectSourcesService;
  let projectId: number;

  function project(name = 'Example'): number {
    return db.insert(chatProjects).values({ name, icon: 'book', color: 'blue', instructions: '', created_at: new Date(), updated_at: new Date() }).returning().get().id;
  }
  function chunk(sourceId: number): number {
    return (db.$client.prepare('SELECT id FROM project_source_chunks WHERE source_id = ?').get(sourceId) as { id: number }).id;
  }
  function add(text: string, id = projectId) { return sources.addText(id, { title: text.slice(0, 30), text }); }

  beforeEach(() => {
    db = createDb(':memory:');
    embeddings = new ProjectSourceEmbeddingsService(db);
    sources = new ProjectSourcesService(db);
    projectId = project();
  });
  afterEach(() => { db.$client.close(); jest.restoreAllMocks(); });

  it('queues only ready file/text/url chunks in id order with a 64 limit and reports per-model stats', () => {
    const text = add('Metin kaynağı');
    const url = db.insert(projectSources).values({ project_id: projectId, kind: 'url', title: 'URL', size_bytes: 0, status: 'ready', created_at: new Date(), updated_at: new Date() }).returning().get();
    const file = db.insert(projectSources).values({ project_id: projectId, kind: 'file', title: 'File', size_bytes: 0, status: 'ready', created_at: new Date(), updated_at: new Date() }).returning().get();
    const vault = db.insert(projectSources).values({ project_id: projectId, kind: 'vault', title: 'Vault', size_bytes: 0, status: 'ready', created_at: new Date(), updated_at: new Date() }).returning().get();
    const error = db.insert(projectSources).values({ project_id: projectId, kind: 'file', title: 'Error', size_bytes: 0, status: 'error', created_at: new Date(), updated_at: new Date() }).returning().get();
    for (const source of [url, file, vault, error]) db.insert(projectSourceChunks).values({ source_id: source.id, seq: 0, text: 'Text', search_text: 'text' }).run();
    expect(embeddings.pending(MODEL).map((item) => item.chunk_id)).toEqual([chunk(text.id), chunk(url.id), chunk(file.id)]);
    embeddings.put(MODEL, [{ chunk_id: chunk(text.id), vector: [3, 4] }]);
    expect(embeddings.stats(MODEL)).toEqual({ indexed: 1, total: 3 });
    expect(embeddings.stats('other')).toEqual({ indexed: 0, total: 3 });
    expect(embeddings.pending(MODEL, 1)).toHaveLength(1);
    expect(embeddings.pending('other', 1000).length).toBeLessThanOrEqual(64);
    expect(() => embeddings.pending('', 1)).toThrow(BadRequestException);
    expect(() => embeddings.pending(MODEL, 0)).toThrow(BadRequestException);
  });

  it('normalizes, replaces, skips removed chunks, separates models and rolls back mismatched dimensions with 409', () => {
    const first = chunk(add('First').id);
    const second = chunk(add('Second').id);
    embeddings.put(MODEL, [{ chunk_id: first, vector: [3, 4] }, { chunk_id: 999999, vector: [1] }]);
    const stored = db.$client.prepare('SELECT * FROM project_source_chunk_embeddings').get() as { vector: Buffer; dim: number };
    expect(stored.dim).toBe(2);
    expect(decodeVector(stored.vector)[0]).toBeCloseTo(0.6);
    expect(() => embeddings.put(MODEL, [{ chunk_id: second, vector: [1, 0] }, { chunk_id: first, vector: [1] }])).toThrow(ConflictException);
    expect(embeddings.stats(MODEL).indexed).toBe(1);
    embeddings.put('ollama:other', [{ chunk_id: second, vector: [1] }]);
    embeddings.put(MODEL, [{ chunk_id: first, vector: [0, 2] }]);
    expect(decodeVector((db.$client.prepare('SELECT vector FROM project_source_chunk_embeddings WHERE model_key = ?').get(MODEL) as { vector: Buffer }).vector)).toEqual([0, 1]);
    embeddings.delete(MODEL);
    expect(embeddings.stats('ollama:other').indexed).toBe(0);
    expect(embeddings.stats(MODEL).indexed).toBe(1);
    embeddings.delete();
    expect(embeddings.stats(MODEL).indexed).toBe(0);
  });

  it('enforces batch limits and validates all items before any write', () => {
    const id = chunk(add('Text').id);
    for (const items of [null, {}, [{ chunk_id: 0, vector: [1] }], [{ chunk_id: id, vector: [0] }], Array.from({ length: 65 }, () => ({ chunk_id: id, vector: [1] }))]) {
      expect(() => embeddings.put(MODEL, items)).toThrow(BadRequestException);
    }
    expect(() => embeddings.put(MODEL, [{ chunk_id: id, vector: [1] }, { chunk_id: id, vector: [Infinity] }])).toThrow(BadRequestException);
    expect(embeddings.stats(MODEL).indexed).toBe(0);
  });

  it('cleans embeddings on source deletion and project deletion and rolls cleanup back with its transaction', async () => {
    const first = add('First source');
    const second = add('Second source');
    embeddings.put(MODEL, [{ chunk_id: chunk(first.id), vector: [1] }, { chunk_id: chunk(second.id), vector: [1] }]);
    expect(() => db.transaction((tx) => { sources.removeAllForProject(projectId, tx); throw new Error('rollback'); })).toThrow('rollback');
    expect(embeddings.stats(MODEL).indexed).toBe(2);
    await sources.remove(projectId, first.id);
    expect(embeddings.stats(MODEL).indexed).toBe(1);
    sources.removeAllForProject(projectId);
    expect(embeddings.stats(MODEL)).toEqual({ indexed: 0, total: 0 });
    await Promise.resolve();
  });

  it('cleans all model vectors when URL chunks are refreshed and old pending ids become harmless', async () => {
    let body = 'Old document';
    const fetcher: UrlFetcher = { fetch: async () => ({ statusCode: 200, headers: { 'content-type': 'text/plain' }, body: Buffer.from(body) }) };
    sources = new ProjectSourcesService(db, fetcher);
    const source = await sources.addUrl(projectId, { url: 'https://example.invalid/document' });
    const oldChunk = chunk(source.id);
    embeddings.put(MODEL, [{ chunk_id: oldChunk, vector: [1] }]);
    embeddings.put('other', [{ chunk_id: oldChunk, vector: [1, 0] }]);
    body = 'New document';
    await sources.refreshUrl(projectId, source.id);
    expect(embeddings.stats(MODEL)).toEqual({ indexed: 0, total: 1 });
    embeddings.put(MODEL, [{ chunk_id: oldChunk, vector: [1] }]);
    expect(embeddings.stats(MODEL).indexed).toBe(0);
    expect(embeddings.pending(MODEL)[0].text).toBe(body);
  });

  it('retains old GET results and returns keyword/hybrid modes, semantic-only snippets and project isolation', async () => {
    const keyword = add('Kitap toplantı notları');
    const semantic = add('Görüşmede alınan kararlar '.repeat(30));
    const foreign = add('Başka proje', project('Other'));
    embeddings.put(MODEL, [{ chunk_id: chunk(semantic.id), vector: [1, 0] }, { chunk_id: chunk(foreign.id), vector: [1, 0] }]);
    const old = sources.search(projectId, 'kitap');
    expect(old).toHaveLength(1);
    expect(old[0]).toMatchObject({ source_id: keyword.id });
    expect(old[0]).not.toHaveProperty('mode');
    expect(await sources.search(projectId, 'kitap', 8, {})).toEqual({ results: old, mode: 'keyword' });
    expect(await sources.search(projectId, 'kitap', 8, { vector: [1], model_key: MODEL })).toEqual({ results: old, mode: 'keyword' });
    expect((await sources.search(projectId, 'kitap', 8, { vector: [1, 0], model_key: 'missing' })).mode).toBe('keyword');
    const result = await sources.search(projectId, 'kitabı', 8, { vector: [2, 0], model_key: MODEL });
    expect(result.mode).toBe('hybrid');
    expect(result.results.map((hit) => hit.source_id)).toEqual([semantic.id]);
    expect(result.results[0].snippet).toBe(Array.from(semantic.content).slice(0, 240).join(''));
    const hybrid = await sources.search(projectId, 'kitap', 8, { vector: [1, 0], model_key: MODEL });
    expect(hybrid.results.map((hit) => hit.source_id)).toEqual([keyword.id, semantic.id]);
    expect(await sources.search(projectId, 'kitap', 0, { vector: [1, 0], model_key: MODEL })).toEqual({ results: [], mode: 'keyword' });
  });

  it('preserves the GET keyword snippet for a shared hit with a match at character 300', async () => {
    const source = add(`${'Başlangıç '.repeat(30)}arananterim son bölüm`);
    embeddings.put(MODEL, [{ chunk_id: chunk(source.id), vector: [1, 0] }]);
    const keyword = sources.search(projectId, 'arananterim');
    expect(keyword).toHaveLength(1);
    expect(keyword[0].snippet).toContain('arananterim');
    expect(source.content.indexOf('arananterim')).toBe(300);
    const hybrid = await sources.search(projectId, 'arananterim', 8, { vector: [1, 0], model_key: MODEL });
    expect(hybrid.mode).toBe('hybrid');
    expect(hybrid.results[0].snippet).toBe(keyword[0].snippet);
  });

  it('uses indexed project-scoped embedding pages without model scans or temporary sorting', async () => {
    const first = add('First project chunk');
    const foreign = add('Foreign project chunk', project('Foreign'));
    const second = add('Second project chunk');
    embeddings.put(MODEL, [first, foreign, second].map((source) => ({ chunk_id: chunk(source.id), vector: [1, 0] })));
    const prepare = jest.spyOn(db.$client, 'prepare');
    const result = await sources.search(projectId, 'unmatched', 8, { vector: [1, 0], model_key: MODEL });
    expect(result.results.map((hit) => hit.source_id)).toEqual([first.id, second.id]);
    const pageSql = prepare.mock.calls.map(([query]) => query).find((query) => /SELECT[\s\S]*e\.vector/.test(query))!;
    expect(pageSql).toBeDefined();
    const dimSql = prepare.mock.calls.map(([query]) => query).find((query) => /SELECT e\.dim/.test(query))!;
    const dimPlan = (db.$client.prepare(`EXPLAIN QUERY PLAN ${dimSql}`).all(projectId, MODEL) as { detail: string }[])
      .map((row) => row.detail).join('\n');
    expect(dimPlan).toContain('SEARCH s USING INDEX project_sources_project_id_idx (project_id=?)');
    expect(dimPlan).toContain('SEARCH c USING COVERING INDEX project_source_chunks_source_id_idx (source_id=?)');
    expect(dimPlan).toMatch(/SEARCH e USING INDEX \w+ \((?:model_key=\? AND chunk_id=\?|chunk_id=\? AND model_key=\?)\)/);
    expect(dimPlan).not.toMatch(/\bSCAN\b/);
    for (const cursor of [0, chunk(first.id), chunk(foreign.id)]) {
      const plan = (db.$client.prepare(`EXPLAIN QUERY PLAN ${pageSql}`).all({ modelKey: MODEL, projectId, cursor, batchSize: 250 }) as { detail: string }[])
        .map((row) => row.detail).join('\n');
      expect(plan).toMatch(/SEARCH e USING INDEX project_source_embeddings_model_chunk_idx \(model_key=\? AND chunk_id[=>]/);
      expect(plan).toMatch(/SEARCH \w+ USING INDEX project_sources_project_id_idx \(project_id=\?\)/);
      expect(plan).toMatch(/SEARCH \w+ USING COVERING INDEX project_source_chunks_source_id_idx \(source_id=\? AND id>\?\)/);
      expect(plan).toContain('LIST SUBQUERY');
      expect(plan).not.toMatch(/\bSCAN\b|TEMP B-TREE/);
    }
  });

  function populateChunks(count: number) {
    const source = add('Bulk');
    const insert = db.$client.prepare('INSERT INTO project_source_chunks (source_id, seq, text, search_text) VALUES (?, ?, ?, ?)');
    const vector = db.$client.prepare('INSERT INTO project_source_chunk_embeddings (chunk_id, model_key, dim, vector, created_at) VALUES (?, ?, 2, ?, 0)');
    const blob = encodeVector([1, 0]);
    db.$client.transaction(() => {
      for (let seq = 1; seq < count; seq += 1) {
        const row = insert.run(source.id, seq, 'Semantic chunk', 'semantic chunk');
        vector.run(row.lastInsertRowid, MODEL, blob);
      }
      vector.run(chunk(source.id), MODEL, blob);
    })();
  }

  it('yields to other tasks in a 5000-chunk scan and retains only 30 candidates', async () => {
    populateChunks(5000);
    let otherTaskRan = false;
    setImmediate(() => { otherTaskRan = true; });
    const result = await sources.search(projectId, 'unmatched', 99, { vector: [1, 0], model_key: MODEL });
    expect(otherTaskRan).toBe(true);
    expect(result.mode).toBe('hybrid');
    expect(result.results).toHaveLength(20);
    expect(result.results.map((hit) => hit.seq)).toEqual(Array.from({ length: 20 }, (_, index) => index));
  });

  it('caps pending batches at 64 while keeping model-specific coverage', () => {
    populateChunks(70);
    const pending = embeddings.pending('ollama:new', 1000);
    expect(pending).toHaveLength(64);
    expect(pending.map((item) => item.chunk_id)).toEqual([...pending.map((item) => item.chunk_id)].sort((a, b) => a - b));
    expect(embeddings.stats('ollama:new')).toEqual({ indexed: 0, total: 70 });
    expect(embeddings.stats(MODEL)).toEqual({ indexed: 70, total: 70 });
  });

  it('falls back without scanning above 50000 chunks and logs no source contents', async () => {
    populateChunks(50001);
    const warning = jest.spyOn(Logger.prototype, 'warn').mockImplementation(() => undefined);
    const result = await sources.search(projectId, 'Bulk', 8, { vector: [1, 0], model_key: MODEL });
    expect(result).toEqual({ results: sources.search(projectId, 'Bulk'), mode: 'keyword' });
    expect(warning).toHaveBeenCalledWith('Vektör tarama sınırı aşıldı; kelime araması kullanılıyor');
  });

  it('wires portless controller calls for the new endpoints and keeps the GET search signature', async () => {
    const source = add('Işık kitap');
    const controller = new ProjectSourceEmbeddingsController(embeddings);
    const search = new ProjectSourcesController(sources, {} as EventsService);
    const pending = controller.pending(MODEL, '1');
    expect(pending).toEqual([{ chunk_id: chunk(source.id), text: 'Işık kitap' }]);
    expect(controller.put({ model_key: MODEL, items: [{ chunk_id: pending[0].chunk_id, vector: [1, 0] }] })).toEqual({ status: 'ok' });
    expect(controller.stats(MODEL)).toEqual({ indexed: 1, total: 1 });
    expect(await search.searchHybrid(String(projectId), { q: 'kitabı', vector: [1, 0], model_key: MODEL })).toMatchObject({ mode: 'hybrid' });
    expect(search.search(String(projectId), 'ışık')).toEqual(sources.search(projectId, 'ışık'));
    for (const body of [null, [], {}, { q: 'test', limit: '1' }, { q: 'test', vector: ['1'] }, { q: 'test', model_key: 1 }]) expect(() => search.searchHybrid(String(projectId), body)).toThrow(BadRequestException);
    expect(controller.delete(MODEL)).toEqual({ status: 'deleted' });
    controller.delete();
    expect(controller.stats(MODEL).indexed).toBe(0);
  });
});

describe('Reciprocal Rank Fusion', () => {
  const hit = (id: number, seq = 0): ProjectSourceSearchResult => ({ source_id: id, title: String(id), seq, snippet: 'Text', score: -1 });
  it('fuses keyword-only, vector-only and overlapping rankings by chunk', () => {
    expect(fuseRanks([hit(1), hit(2)], [], 8).map((item) => item.source_id)).toEqual([1, 2]);
    expect(fuseRanks([], [hit(2), hit(1)], 8).map((item) => item.source_id)).toEqual([2, 1]);
    const combined = fuseRanks([hit(1), hit(2)], [hit(2), hit(3)], 8);
    expect(combined.map((item) => item.source_id)).toEqual([2, 1, 3]);
    expect(combined[0].score).toBeCloseTo(1 / 62 + 1 / 61);
    expect(fuseRanks([hit(1, 0)], [hit(1, 1)], 8)).toHaveLength(2);
    expect(fuseRanks([hit(1)], [hit(2)], 1)).toHaveLength(1);
  });
});

describe('embedding migrations', () => {
  it('applies on an empty database and preserves existing sources, chunks and FTS data', () => {
    const folder = join(__dirname, '../../drizzle');
    const journal = JSON.parse(readFileSync(join(folder, 'meta/_journal.json'), 'utf8')) as { entries: Array<{ tag: string; idx: number }> };
    const sqlite = new Database(':memory:');
    for (const entry of journal.entries.filter((entry) => entry.idx < 44)) sqlite.exec(readFileSync(join(folder, `${entry.tag}.sql`), 'utf8'));
    sqlite.exec(`INSERT INTO chat_projects (id, name, icon, color, instructions, created_at, updated_at) VALUES (1, 'Project', 'book', 'blue', '', 0, 0);
      INSERT INTO project_sources (id, project_id, kind, title, size_bytes, status, content, summary, created_at, updated_at) VALUES (1, 1, 'text', 'Book', 4, 'ready', 'kitap', 'old summary', 0, 0);
      INSERT INTO project_source_chunks (id, source_id, seq, text, search_text) VALUES (1, 1, 0, 'kitap', 'kitap');`);
    for (const entry of journal.entries.filter((entry) => entry.idx >= 44)) {
      sqlite.exec(readFileSync(join(folder, `${entry.tag}.sql`), 'utf8'));
      if (entry.idx === 44) sqlite.prepare('INSERT INTO project_source_chunk_embeddings (chunk_id, model_key, dim, vector, created_at) VALUES (1, ?, 2, ?, 0)').run(MODEL, encodeVector([1, 0]));
    }
    expect(sqlite.prepare('SELECT content, summary FROM project_sources').get()).toEqual({ content: 'kitap', summary: 'old summary' });
    expect(sqlite.prepare("SELECT rowid FROM project_source_fts WHERE project_source_fts MATCH 'kitap'").get()).toEqual({ rowid: 1 });
    const stored = sqlite.prepare('SELECT model_key, vector FROM project_source_chunk_embeddings').get() as { model_key: string; vector: Buffer };
    expect(stored.model_key).toBe(MODEL);
    expect(decodeVector(stored.vector)).toEqual([1, 0]);
    expect(sqlite.prepare("PRAGMA index_info('project_source_embeddings_model_chunk_idx')").all())
      .toEqual([expect.objectContaining({ name: 'model_key' }), expect.objectContaining({ name: 'chunk_id' })]);
    sqlite.prepare('DELETE FROM project_source_chunks WHERE id = 1').run();
    expect(sqlite.prepare('SELECT COUNT(*) AS n FROM project_source_chunk_embeddings').get()).toEqual({ n: 0 });
    sqlite.close();
    const empty = createDb(':memory:');
    expect(empty.$client.prepare('SELECT COUNT(*) AS n FROM project_source_chunk_embeddings').get()).toEqual({ n: 0 });
    empty.$client.close();
  });
});
