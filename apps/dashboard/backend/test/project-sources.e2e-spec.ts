import { INestApplication } from '@nestjs/common';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test, TestingModule } from '@nestjs/testing';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import request from 'supertest';
import { App } from 'supertest/types';
import { AppModule } from '../src/app.module';
import { configureApp } from '../src/app.config';
import { createDb, type DrizzleDb } from '../src/db/client';
import { DB } from '../src/db/database.module';
import { URL_FETCHER, type UrlFetcher, type UrlFetchResult } from '../src/project-sources/url-fetch';
import { VAULT_GATEWAY_CLIENT, type VaultGatewayClient, type VaultResolveResult } from '../src/project-sources/vault-gateway';

interface SourceView {
  id: number;
  content: string;
  summary_status: string;
  summary: string;
}

interface ChangePage {
  cursor: number;
  events: Array<{
    collection: string;
    entity_id: string;
    kind: string;
  }>;
}

class E2eUrlFetcher implements UrlFetcher {
  result: UrlFetchResult | undefined;
  error: unknown;

  async fetch(_url: string): Promise<UrlFetchResult> {
    if (this.error) throw this.error;
    if (!this.result) throw new Error('Fake URL response is not configured');
    return this.result;
  }
}

class E2eVaultGateway implements VaultGatewayClient {
  result: VaultResolveResult | undefined;
  error: unknown;

  async resolve(_ref: string): Promise<VaultResolveResult> {
    if (this.error) throw this.error;
    if (!this.result) throw new Error('Fake vault response is not configured');
    return this.result;
  }
}

describe('Project sources HTTP (e2e)', () => {
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let sourceRoot: string;
  let previousSourceRoot: string | undefined;
  let previousTasksToken: string | undefined;
  let previousLegacyToken: string | undefined;
  let urlFetcher: E2eUrlFetcher;
  let vaultGateway: E2eVaultGateway;
  const token = 'test-legacy-token';

  beforeEach(async () => {
    previousSourceRoot = process.env.AMADEUS_PROJECT_SOURCES_DIR;
    previousTasksToken = process.env.AMADEUS_TASKS_TOKEN;
    previousLegacyToken = process.env.AMADEUS_LEGACY_TOKEN;
    sourceRoot = mkdtempSync(join(tmpdir(), 'amadeus-project-sources-e2e-'));
    process.env.AMADEUS_PROJECT_SOURCES_DIR = sourceRoot;
    process.env.AMADEUS_TASKS_TOKEN = token;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    urlFetcher = new E2eUrlFetcher();
    vaultGateway = new E2eVaultGateway();
    db = createDb(':memory:');

    const moduleFixture: TestingModule = await Test.createTestingModule({
      imports: [AppModule],
    })
      .overrideProvider(DB)
      .useValue(db)
      .overrideProvider(URL_FETCHER)
      .useValue(urlFetcher)
      .overrideProvider(VAULT_GATEWAY_CLIENT)
      .useValue(vaultGateway)
      .compile();
    const nest = moduleFixture.createNestApplication<NestExpressApplication>({
      bodyParser: false,
    });
    configureApp(nest);
    await nest.init();
    app = nest as unknown as INestApplication<App>;
  });

  afterEach(async () => {
    await app.close();
    db.$client.close();
    if (previousSourceRoot === undefined) {
      delete process.env.AMADEUS_PROJECT_SOURCES_DIR;
    } else {
      process.env.AMADEUS_PROJECT_SOURCES_DIR = previousSourceRoot;
    }
    if (previousTasksToken === undefined) {
      delete process.env.AMADEUS_TASKS_TOKEN;
    } else {
      process.env.AMADEUS_TASKS_TOKEN = previousTasksToken;
    }
    if (previousLegacyToken === undefined) {
      delete process.env.AMADEUS_LEGACY_TOKEN;
    } else {
      process.env.AMADEUS_LEGACY_TOKEN = previousLegacyToken;
    }
    rmSync(sourceRoot, { recursive: true, force: true });
  });

  const authed = (req: request.Test) =>
    req.set('Authorization', `Bearer ${token}`);

  async function createProject(): Promise<number> {
    const created = await authed(
      request(app.getHttpServer()).post('/chat-projects'),
    )
      .send({ name: `Sources ${Date.now()}`, icon: 'folder', color: 'blue' })
      .expect(201);
    return (created.body as { id: number }).id;
  }

  function projectSources(projectId: number): string {
    return `/chat-projects/${projectId}/sources`;
  }

  it('indexes chunks through embedding endpoints, searches hybrid and cleans removed source vectors', async () => {
    const projectId = await createProject();
    const route = projectSources(projectId);
    const added = await authed(request(app.getHttpServer()).post(`${route}/text`)).send({ title: 'Meeting', text: 'Görüşmedeki kararlar' }).expect(201);
    const modelKey = 'ollama:bge-m3';
    const pending = await authed(request(app.getHttpServer()).get('/project-source-embeddings/pending')).query({ model_key: modelKey, limit: 16 }).expect(200);
    const chunkId = pending.body[0].chunk_id;
    await authed(request(app.getHttpServer()).put('/project-source-embeddings')).send({ model_key: modelKey, items: [{ chunk_id: chunkId, vector: [3, 4] }] }).expect(200);
    await authed(request(app.getHttpServer()).get('/project-source-embeddings/stats')).query({ model_key: modelKey }).expect(200, { indexed: 1, total: 1 });
    const hybrid = await authed(request(app.getHttpServer()).post(`${route}/search`)).send({ q: 'toplantıda ne konuştuk', vector: [3, 4], model_key: modelKey }).expect(200);
    expect(hybrid.body).toMatchObject({ mode: 'hybrid', results: [expect.objectContaining({ source_id: added.body.id })] });
    const keyword = await authed(request(app.getHttpServer()).get(`${route}/search`)).query({ q: 'Görüşmedeki' }).expect(200);
    expect(Array.isArray(keyword.body)).toBe(true);
    const mismatch = await authed(request(app.getHttpServer()).post(`${route}/search`)).send({ q: 'Görüşmedeki', vector: [1], model_key: modelKey }).expect(200);
    expect(mismatch.body).toEqual({ mode: 'keyword', results: keyword.body });
    await authed(request(app.getHttpServer()).put('/project-source-embeddings')).send({ model_key: modelKey, items: [{ chunk_id: chunkId, vector: [1] }] }).expect(409);
    await authed(request(app.getHttpServer()).put('/project-source-embeddings')).send({ model_key: modelKey, items: [{ chunk_id: chunkId, vector: [0, 0] }] }).expect(400);
    await authed(request(app.getHttpServer()).delete('/project-source-embeddings')).query({ except_model_key: modelKey }).expect(200);
    await authed(request(app.getHttpServer()).delete(`${route}/${added.body.id}`)).expect(200);
    await authed(request(app.getHttpServer()).get('/project-source-embeddings/stats')).query({ model_key: modelKey }).expect(200, { indexed: 0, total: 0 });
    await authed(request(app.getHttpServer()).put('/project-source-embeddings')).send({ model_key: modelKey, items: [{ chunk_id: chunkId, vector: [1] }] }).expect(200);
    await authed(request(app.getHttpServer()).delete('/project-source-embeddings')).expect(200);
  });

  it('returns 409 for a refreshed source and accepts only its current summary version', async () => {
    const projectId = await createProject();
    const route = projectSources(projectId);
    urlFetcher.result = {
      statusCode: 200,
      headers: { 'content-type': 'text/plain' },
      body: Buffer.from('Old content'),
    };
    const added = await authed(
      request(app.getHttpServer()).post(`${route}/url`),
    )
      .send({ url: 'https://example.com/conditional-summary' })
      .expect(201);
    const sourceId = (added.body as SourceView).id;
    const oldPending = await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending'),
    ).expect(200);
    const oldVersion = (
      oldPending.body as Array<{ content_version: number }>
    )[0].content_version;
    expect(oldVersion).toBe(1);
    urlFetcher.result.body = Buffer.from('New content');
    await authed(
      request(app.getHttpServer()).post(`${route}/${sourceId}/refresh`),
    ).expect(201);
    const before = await authed(
      request(app.getHttpServer()).get('/events'),
    ).expect(200);
    for (const result of [{ summary: 'Old summary' }, { failed: true }]) {
      const conflict = await authed(
        request(app.getHttpServer()).put(`${route}/${sourceId}/summary`),
      )
        .send({ ...result, if_content_version: oldVersion })
        .expect(409);
      expect(conflict.body.message).toBe('Kaynak özet yazılırken değişti');
    }
    const after = await authed(
      request(app.getHttpServer())
        .get('/events')
        .query({ cursor: before.body.cursor }),
    ).expect(200);
    expect((after.body as ChangePage).events).toEqual([]);
    const pending = await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending'),
    ).expect(200);
    expect(pending.body).toContainEqual(
      expect.objectContaining({
        id: sourceId,
        content_version: 2,
        content_head: 'New content',
      }),
    );
    await authed(
      request(app.getHttpServer()).put(`${route}/${sourceId}/summary`),
    )
      .send({ summary: 'New summary', if_content_version: 2 })
      .expect(200);
    const saved = await authed(
      request(app.getHttpServer()).get(`${route}/${sourceId}`),
    ).expect(200);
    expect(saved.body).toMatchObject({
      summary: 'New summary',
      summary_status: 'ready',
      content: 'New content',
      content_version: 2,
    });
  });

  it('serves list, search, content, paged read, summaries, pending, events, and deletion', async () => {
    const projectId = await createProject();
    const route = projectSources(projectId);
    await authed(request(app.getHttpServer()).get(route)).expect(200, []);

    const before = await authed(request(app.getHttpServer()).get('/events'))
      .expect(200);
    const added = await authed(request(app.getHttpServer()).post(`${route}/text`))
      .send({ title: 'Işık notları', text: 'Işık bugün parlak. Sonraki satır.' })
      .expect(201);
    const source = added.body as SourceView;

    const events = await authed(
      request(app.getHttpServer()).get('/events').query({ cursor: before.body.cursor }),
    ).expect(200);
    expect((events.body as ChangePage).events).toContainEqual(
      expect.objectContaining({
        collection: 'project_sources',
        entity_id: String(source.id),
        kind: 'created',
      }),
    );

    const listed = await authed(request(app.getHttpServer()).get(route)).expect(200);
    expect(listed.body).toEqual([
      expect.objectContaining({ id: source.id, title: 'Işık notları' }),
    ]);
    expect(listed.body[0]).not.toHaveProperty('content');

    const search = await authed(
      request(app.getHttpServer()).get(`${route}/search`).query({ q: 'ışık' }),
    ).expect(200);
    expect(search.body).toEqual(
      expect.arrayContaining([expect.objectContaining({ source_id: source.id })]),
    );

    const fetched = await authed(
      request(app.getHttpServer()).get(`${route}/${source.id}`),
    ).expect(200);
    expect((fetched.body as SourceView).content).toContain('Işık bugün');

    const firstPage = await authed(
      request(app.getHttpServer()).get(`${route}/${source.id}/read`)
        .query({ offset: 0, limit: 4 }),
    ).expect(200);
    const secondPage = await authed(
      request(app.getHttpServer()).get(`${route}/${source.id}/read`)
        .query({ offset: 4, limit: 6 }),
    ).expect(200);
    expect(firstPage.body.text + secondPage.body.text).toBe('Işık bugün');
    expect(firstPage.body.truncated).toBe(true);

    const pending = await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending'),
    ).expect(200);
    expect(pending.body).toEqual(
      expect.arrayContaining([expect.objectContaining({ id: source.id, kind: 'text' })]),
    );
    await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending')
        .query({ limit: 1 }),
    ).expect(200);

    const summaryEventsBefore = await authed(
      request(app.getHttpServer()).get('/events'),
    ).expect(200);
    await authed(
      request(app.getHttpServer()).put(`${route}/${source.id}/summary`),
    )
      .send({ summary: 'Özet hazır' })
      .expect(200);
    const summarized = await authed(
      request(app.getHttpServer()).get(`${route}/${source.id}`),
    ).expect(200);
    expect(summarized.body).toMatchObject({
      summary: 'Özet hazır',
      summary_status: 'ready',
    });
    const summaryEvents = await authed(
      request(app.getHttpServer()).get('/events')
        .query({ cursor: summaryEventsBefore.body.cursor }),
    ).expect(200);
    expect((summaryEvents.body as ChangePage).events).toContainEqual(
      expect.objectContaining({
        collection: 'project_sources',
        entity_id: String(source.id),
        kind: 'updated',
      }),
    );
    const afterSummary = await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending'),
    ).expect(200);
    expect(afterSummary.body).not.toEqual(
      expect.arrayContaining([expect.objectContaining({ id: source.id })]),
    );

    const failedSource = await authed(
      request(app.getHttpServer()).post(`${route}/text`),
    )
      .send({ title: 'Başarısız özet', text: 'Bekleyen içerik.' })
      .expect(201);
    await authed(
      request(app.getHttpServer()).put(`${route}/${failedSource.body.id}/summary`),
    )
      .send({ failed: true })
      .expect(200);
    const failed = await authed(
      request(app.getHttpServer()).get(`${route}/${failedSource.body.id}`),
    ).expect(200);
    expect(failed.body.summary_status).toBe('failed');
    const afterFailure = await authed(
      request(app.getHttpServer()).get('/project-source-summaries/pending'),
    ).expect(200);
    expect(afterFailure.body).not.toEqual(
      expect.arrayContaining([
        expect.objectContaining({ id: failedSource.body.id }),
      ]),
    );

    const deletePageBefore = await authed(
      request(app.getHttpServer()).get('/events'),
    ).expect(200);
    await authed(
      request(app.getHttpServer()).delete(`${route}/${source.id}`),
    )
      .expect(200, { status: 'deleted' });
    const deletedEvents = await authed(
      request(app.getHttpServer()).get('/events')
        .query({ cursor: deletePageBefore.body.cursor }),
    ).expect(200);
    expect((deletedEvents.body as ChangePage).events).toContainEqual(
      expect.objectContaining({
        collection: 'project_sources',
        entity_id: String(source.id),
        kind: 'deleted',
      }),
    );
    await authed(request(app.getHttpServer()).get(`${route}/${source.id}`))
      .expect(404);
  });

  it('adds files, URL sources, and live vault references', async () => {
    const projectId = await createProject();
    const route = projectSources(projectId);
    const file = await authed(
      request(app.getHttpServer()).post(`${route}/file`),
    )
      .send({
        name: 'brief.txt',
        content_base64: Buffer.from('Dosya içeriği').toString('base64'),
      })
      .expect(201);
    expect(file.body).toMatchObject({
      kind: 'file',
      status: 'ready',
      content: 'Dosya içeriği',
      has_file: true,
    });
    urlFetcher.result = {
      statusCode: 200,
      headers: { 'content-type': 'text/html; charset=utf-8' },
      body: Buffer.from('<title>Kaynak sayfası</title><main>Sayfa metni</main>'),
    };
    const url = await authed(request(app.getHttpServer()).post(`${route}/url`))
      .send({ url: 'https://example.invalid/guide/#section' })
      .expect(201);
    expect(url.body).toMatchObject({
      kind: 'url',
      title: 'Kaynak sayfası',
      url: 'https://example.invalid/guide/',
      content: 'Sayfa metni',
      status: 'ready',
    });
    await authed(request(app.getHttpServer()).post(`${route}/url`))
      .send({ url: 'https://example.invalid/guide/' })
      .expect(409);

    urlFetcher.result = {
      statusCode: 200,
      headers: { 'content-type': 'text/plain' },
      body: Buffer.from('Yenilenen sayfa metni'),
    };
    const refreshed = await authed(
      request(app.getHttpServer()).post(`${route}/${url.body.id}/refresh`),
    ).expect(201);
    expect(refreshed.body).toMatchObject({
      content: 'Yenilenen sayfa metni',
      summary_status: 'pending',
    });

    vaultGateway.result = {
      ref: 'Projects/Test',
      type: 'folder',
      name: 'Test',
      notes: 4,
    };
    const vault = await authed(request(app.getHttpServer()).post(`${route}/vault`))
      .send({ ref: 'Projects/Test' })
      .expect(201);
    expect(vault.body).toMatchObject({
      kind: 'vault',
      vault_ref: 'Projects/Test',
      ref_kind: 'folder',
      ref_count: 4,
      status: 'ready',
      summary_status: 'ready',
      content: '',
    });
    await authed(request(app.getHttpServer()).get(`${route}/${vault.body.id}/read`))
      .expect(409);
    const listed = await authed(request(app.getHttpServer()).get(route)).expect(200);
    expect(listed.body).toEqual(
      expect.arrayContaining([
        expect.objectContaining({ id: vault.body.id, ref_kind: 'folder', ref_count: 4 }),
      ]),
    );
  });

  it('keeps old URL content after a failed refresh and rejects blocked addresses', async () => {
    const projectId = await createProject();
    const route = projectSources(projectId);
    urlFetcher.result = {
      statusCode: 200,
      headers: { 'content-type': 'text/plain' },
      body: Buffer.from('previous source content'),
    };
    const source = await authed(request(app.getHttpServer()).post(`${route}/url`))
      .send({ url: 'https://example.invalid/refresh' })
      .expect(201);
    urlFetcher.error = new Error('offline');
    await authed(request(app.getHttpServer()).post(`${route}/${source.body.id}/refresh`))
      .expect(502);
    const unchanged = await authed(
      request(app.getHttpServer()).get(`${route}/${source.body.id}`),
    ).expect(200);
    expect(unchanged.body.content).toBe('previous source content');
    await authed(request(app.getHttpServer()).post(`${route}/url`))
      .send({ url: 'http://127.1/private' })
      .expect(400);
    expect((await authed(request(app.getHttpServer()).get(route)).expect(200)).body)
      .toHaveLength(1);
  });

  it('returns 400 for malformed ids, queries, bodies, and pagination values', async () => {
    await authed(
      request(app.getHttpServer()).get('/chat-projects/nope/sources'),
    )
      .expect(400)
      .expect((res) => {
        expect(res.body.message).toBe('Geçersiz sohbet projesi id');
      });
    const projectId = await createProject();
    const route = projectSources(projectId);

    await authed(request(app.getHttpServer()).get(`${route}/search`)).expect(400);
    await authed(
      request(app.getHttpServer()).get(`${route}/search`).query({ q: '   ' }),
    ).expect(400);
    await authed(
      request(app.getHttpServer()).get(`${route}/search`)
        .query({ q: 'valid', limit: '1.5' }),
    ).expect(400);
    const existing = await authed(
      request(app.getHttpServer()).post(`${route}/text`),
    )
      .send({ title: 'Sayfalama', text: 'okunacak metin' })
      .expect(201);
    await authed(
      request(app.getHttpServer()).get(`${route}/${existing.body.id}/read`).query({ offset: 'x' }),
    ).expect(400);
    await authed(
      request(app.getHttpServer()).get(`${route}/${existing.body.id}/read`).query({ limit: '0' }),
    ).expect(400);
    await authed(request(app.getHttpServer()).post(`${route}/file`))
      .send({ name: 'brief.txt', content_base64: 'not base64!' })
      .expect(400)
      .expect((res) => {
        expect(res.body.message).toBe('Geçersiz dosya içeriği');
      });
    await authed(request(app.getHttpServer()).post(`${route}/file`))
      .send({ name: '   ', content_base64: 'YQ==' })
      .expect(400);
    await authed(request(app.getHttpServer()).post(`${route}/text`))
      .send({ title: 'Missing text' })
      .expect(400);
    await authed(request(app.getHttpServer()).put(`${route}/1/summary`))
      .send({})
      .expect(400);
    await authed(request(app.getHttpServer()).put(`${route}/1/summary`))
      .send({ summary: 42 })
      .expect(400);
    await authed(
      request(app.getHttpServer()).get(`${route}/not-a-source`),
    ).expect(400);
    await authed(request(app.getHttpServer()).get('/project-source-summaries/pending')
      .query({ limit: 'abc' })).expect(400);
  });

  it('returns 404 for missing projects, missing sources, and cross-project access', async () => {
    await authed(
      request(app.getHttpServer()).get('/chat-projects/999999/sources'),
    ).expect(404);
    const firstProject = await createProject();
    const secondProject = await createProject();
    const created = await authed(
      request(app.getHttpServer()).post(`${projectSources(firstProject)}/text`),
    )
      .send({ title: 'Private to project', text: 'Only this project.' })
      .expect(201);
    const sourceId = (created.body as SourceView).id;

    await authed(
      request(app.getHttpServer()).get(`${projectSources(firstProject)}/999999`),
    ).expect(404);
    await authed(
      request(app.getHttpServer()).get(`${projectSources(secondProject)}/${sourceId}`),
    ).expect(404);
    await authed(
      request(app.getHttpServer()).get(
        `${projectSources(secondProject)}/${sourceId}/read`,
      ),
    ).expect(404);
    await authed(
      request(app.getHttpServer()).delete(
        `${projectSources(secondProject)}/${sourceId}`,
      ),
    ).expect(404);
  });

  it('rejects files larger than 10 MB with 413', async () => {
    const projectId = await createProject();
    const encoded = Buffer.alloc(10 * 1024 * 1024 + 1, 97).toString('base64');
    await authed(
      request(app.getHttpServer()).post(`${projectSources(projectId)}/file`),
    )
      .send({ name: 'large.txt', content_base64: encoded })
      .expect(413);
  });

  it('does not write project source events when its project is deleted', async () => {
    const projectId = await createProject();
    const created = await authed(
      request(app.getHttpServer()).post(`${projectSources(projectId)}/text`),
    )
      .send({ title: 'Will be removed', text: 'Project cascade.' })
      .expect(201);
    const sourceId = (created.body as SourceView).id;
    const beforeDelete = await authed(
      request(app.getHttpServer()).get('/events'),
    ).expect(200);

    await authed(
      request(app.getHttpServer()).delete(`/chat-projects/${projectId}`),
    ).expect(200);
    const afterDelete = await authed(
      request(app.getHttpServer()).get('/events')
        .query({ cursor: beforeDelete.body.cursor }),
    ).expect(200);
    expect((afterDelete.body as ChangePage).events).not.toEqual(
      expect.arrayContaining([
        expect.objectContaining({
          collection: 'project_sources',
          entity_id: String(sourceId),
        }),
      ]),
    );
  });
});
