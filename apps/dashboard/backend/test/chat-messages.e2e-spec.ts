import { INestApplication } from '@nestjs/common';
import type { NestExpressApplication } from '@nestjs/platform-express';
import { Test, TestingModule } from '@nestjs/testing';
import request from 'supertest';
import { App } from 'supertest/types';
import { AppModule } from '../src/app.module';
import { configureApp } from '../src/app.config';

interface MessageView {
  kind: string;
  text: string | null;
}

describe('Chat messages (e2e)', () => {
  let app: INestApplication<App>;
  const token = 'test-legacy-token';

  beforeEach(async () => {
    process.env.AMADEUS_TASKS_TOKEN = token;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    const moduleFixture: TestingModule = await Test.createTestingModule({ imports: [AppModule] }).compile();
    const nest = moduleFixture.createNestApplication<NestExpressApplication>({ bodyParser: false });
    configureApp(nest);
    await nest.init();
    app = nest as unknown as INestApplication<App>;
  });

  afterEach(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    await app.close();
  });

  const authed = (req: request.Test) => req.set('Authorization', `Bearer ${token}`);

  async function newSession(): Promise<number> {
    const created = await authed(request(app.getHttpServer()).post('/chat/sessions'))
      .send({ brand: 'claude', cli_session_id: `e2e-${Date.now()}-${Math.random()}`, title: 'e2e' })
      .expect(201);
    return (created.body as { id: number }).id;
  }

  it('reserves a hidden session, finalizes it into a listed one, and drops an unfinished one', async () => {
    const reserved = await authed(request(app.getHttpServer()).post('/chat/sessions/reserve'))
      .send({ brand: 'claude', title: 'reserved e2e' })
      .expect(201);
    const id = (reserved.body as { id: number }).id;
    const ids = async () => ((await authed(request(app.getHttpServer()).get('/chat/sessions')).expect(200)).body as { id: number }[]).map((row) => row.id);
    expect(await ids()).not.toContain(id);

    const finalized = await authed(request(app.getHttpServer()).post(`/chat/sessions/${id}/finalize`))
      .send({ cli_session_id: 'cli-e2e' })
      .expect(201);
    expect(finalized.body).toMatchObject({ id, cli_session_id: 'cli-e2e', title: 'reserved e2e' });
    expect(await ids()).toContain(id);
    await authed(request(app.getHttpServer()).post(`/chat/sessions/${id}/finalize`)).send({ cli_session_id: 'other' }).expect(409);

    const abandoned = await authed(request(app.getHttpServer()).post('/chat/sessions/reserve'))
      .send({ brand: 'claude', title: 'abandoned' }).expect(201);
    const abandonedId = (abandoned.body as { id: number }).id;
    await authed(request(app.getHttpServer()).delete(`/chat/sessions/${abandonedId}`)).expect(200);
    await authed(request(app.getHttpServer()).post(`/chat/sessions/${abandonedId}/finalize`)).send({ cli_session_id: 'x' }).expect(404);
  });

  it('saves a conversation in increments and reads it back whole', async () => {
    const id = await newSession();
    const saved = await authed(request(app.getHttpServer()).put(`/chat/sessions/${id}/messages`))
      .send([{ kind: 'user', text: 'a' }, { kind: 'text', text: 'b' }])
      .expect(200);
    const head = saved.body as { count: number; last_id: number };
    expect(head.count).toBe(2);

    const appended = await authed(request(app.getHttpServer()).patch(`/chat/sessions/${id}/messages`))
      .send({ from_seq: 2, expected_count: head.count, expected_last_id: head.last_id,
        items: [{ kind: 'user', text: 'c' }, { kind: 'text', text: 'd' }] })
      .expect(200);
    const next = appended.body as { count: number; last_id: number };
    expect(next.count).toBe(4);
    await authed(request(app.getHttpServer()).patch(`/chat/sessions/${id}/messages`))
      .send({ from_seq: 3, expected_count: next.count, expected_last_id: next.last_id, items: [{ kind: 'text', text: 'd2' }] })
      .expect(200);

    const stored = await authed(request(app.getHttpServer()).get(`/chat/sessions/${id}/messages`)).expect(200);
    expect((stored.body as MessageView[]).map((message) => message.text)).toEqual(['a', 'b', 'c', 'd2']);
  });

  it('answers 409 when the client is out of step, and 400 for a malformed body', async () => {
    const id = await newSession();
    const saved = await authed(request(app.getHttpServer()).put(`/chat/sessions/${id}/messages`))
      .send([{ kind: 'user', text: 'a' }])
      .expect(200);
    const head = saved.body as { count: number; last_id: number };

    await authed(request(app.getHttpServer()).patch(`/chat/sessions/${id}/messages`))
      .send({ from_seq: 1, expected_count: 1, expected_last_id: head.last_id + 1000, items: [{ kind: 'text', text: 'x' }] })
      .expect(409);
    await authed(request(app.getHttpServer()).patch(`/chat/sessions/${id}/messages`))
      .send({ from_seq: 'x', expected_count: 1, expected_last_id: head.last_id, items: [] })
      .expect(400);
    await authed(request(app.getHttpServer()).patch('/chat/sessions/9999/messages'))
      .send({ from_seq: 0, expected_count: 0, expected_last_id: null, items: [] })
      .expect(404);
  });

  it('does not collide with the PATCH that moves a session into a project', async () => {
    const id = await newSession();

    await authed(request(app.getHttpServer()).patch(`/chat/sessions/${id}`)).send({ chat_project_id: null }).expect(200);
  });

  it('accepts a transcript larger than the old 100 KB limit', async () => {
    const id = await newSession();
    const big = Array.from({ length: 200 }, (_, index) => ({ kind: 'text', text: `${index} ${'x'.repeat(1_000)}` }));

    await authed(request(app.getHttpServer()).put(`/chat/sessions/${id}/messages`)).send(big).expect(200);

    const stored = await authed(request(app.getHttpServer()).get(`/chat/sessions/${id}/messages`)).expect(200);
    expect(stored.body).toHaveLength(200);
  });
  it('reads an empty agent_id as "no agent" and a missing one as "any agent"', async () => {
    const title = `agentfilter-${Date.now()}`;
    const create = async (agentId?: string) => (await authed(request(app.getHttpServer()).post('/chat/sessions'))
      .send({ brand: 'claude', cli_session_id: `e2e-${Math.random()}`, title, ...(agentId ? { agent_id: agentId } : {}) })
      .expect(201)).body as { id: number };
    const plain = await create();
    const hera = await create('hera');
    const search = async (query: string) => ((await authed(request(app.getHttpServer()).get(`/chat/sessions/search?${query}`))
      .expect(200)).body as { id: number }[]).map((row) => row.id).sort((a, b) => a - b);
    const q = `q=${title}`;

    expect(await search(q)).toEqual([plain.id, hera.id].sort((a, b) => a - b));
    expect(await search(`${q}&agent_id=`)).toEqual([plain.id]);
    expect(await search(`${q}&agent_id=brand%3Aclaude`)).toEqual([plain.id]);
    expect(await search(`${q}&agent_id=hera`)).toEqual([hera.id]);
    await authed(request(app.getHttpServer()).get(`/chat/sessions/search?${q}&agent_id=a&agent_id=b`)).expect(400);
    // H4.1d: scope all and its exclusions reach the service through the query
    // string (the service spec covers who is in and out).
    expect(await search(`${q}&scope=all`)).toContain(plain.id);
    expect(await search(`${q}&scope=all&exclude_agent_ids=hera`)).toEqual([plain.id]);
    expect(await search(`${q}&agent_id=&exclude_cli_session_id=nope`)).toEqual([plain.id]);
    await authed(request(app.getHttpServer()).get(`/chat/sessions/search?${q}&scope=all&agent_id=hera`)).expect(400);
    await authed(request(app.getHttpServer()).get(`/chat/sessions/search?${q}&scope=nope`)).expect(400);
  });
});
