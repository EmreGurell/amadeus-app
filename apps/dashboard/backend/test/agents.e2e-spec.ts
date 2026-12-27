import { Test } from '@nestjs/testing';
import type { INestApplication } from '@nestjs/common';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AgentsController } from '../src/agents/agents.controller';
import { AgentsService } from '../src/agents/agents.service';
import { EventsService } from '../src/events/events.service';
import { createDb, type DrizzleDb } from '../src/db/client';
import { DB } from '../src/db/database.module';

describe('Agents approval mode (e2e)', () => {
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let previousFetch: typeof fetch;

  beforeEach(async () => {
    previousFetch = global.fetch;
    global.fetch = jest.fn().mockResolvedValue({ ok: true, status: 200 }) as typeof fetch;
    db = createDb(':memory:');
    const module = await Test.createTestingModule({
      controllers: [AgentsController],
      providers: [AgentsService, EventsService, { provide: DB, useValue: db }],
    }).compile();
    app = module.createNestApplication();
    await app.init();
  });

  afterEach(async () => {
    await app.close();
    db.$client.close();
    global.fetch = previousFetch;
  });

  it('defaults to ask, accepts valid PUT modes and rejects an unknown mode with Turkish 400', async () => {
    const body = { id: 'coder', name: 'Coder', persona: 'p', task: 't', brand: 'claude' };
    const created = await request(app.getHttpServer()).post('/agents').send(body).expect(201);
    expect(created.body.approval_mode).toBe('ask');
    for (const approval_mode of ['auto_risky', 'full_auto', 'ask']) {
      const updated = await request(app.getHttpServer()).put('/agents/coder').send({ approval_mode }).expect(200);
      expect(updated.body.approval_mode).toBe(approval_mode);
    }
    const invalid = await request(app.getHttpServer()).put('/agents/coder').send({ approval_mode: 'automatic' }).expect(400);
    expect(invalid.body.message).toContain('approval_mode geçersiz');
    const current = await request(app.getHttpServer()).get('/agents/coder').expect(200);
    expect(current.body.approval_mode).toBe('ask');
  });

  // H4.1c: memory_isolated is set through the same PUT, and returned.
  it('sets memory_isolated through PUT and rejects a non-boolean with Turkish 400', async () => {
    const body = { id: 'gizli', name: 'Gizli', persona: 'p', task: 't', brand: 'claude' };
    const created = await request(app.getHttpServer()).post('/agents').send(body).expect(201);
    expect(created.body.memory_isolated).toBe(false);
    const updated = await request(app.getHttpServer()).put('/agents/gizli').send({ memory_isolated: true }).expect(200);
    expect(updated.body.memory_isolated).toBe(true);
    const pushed = JSON.parse((global.fetch as jest.Mock).mock.calls.at(-1)[1].body);
    expect(pushed.memory_isolated).toBe(true);
    const invalid = await request(app.getHttpServer()).put('/agents/gizli').send({ memory_isolated: 'evet' }).expect(400);
    expect(invalid.body.message).toContain('memory_isolated');
    const listed = await request(app.getHttpServer()).get('/agents').expect(200);
    expect(listed.body[0].memory_isolated).toBe(true);
  });
});
