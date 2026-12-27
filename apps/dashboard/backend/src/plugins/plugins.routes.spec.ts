import type { INestApplication } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import { DatabaseModule } from '../db/database.module';
import { EventsModule } from '../events/events.module';
import { PluginsModule } from './plugins.module';

// H8.2-5a: "/plugins/marketplaces..." must never be read as "/plugins/:id...".
describe('plugin routes', () => {
  const previous = process.env.AMADEUS_DASHBOARD_DB_PATH;
  let app: INestApplication;

  beforeAll(async () => {
    process.env.AMADEUS_DASHBOARD_DB_PATH = ':memory:';
    const module = await Test.createTestingModule({ imports: [DatabaseModule, EventsModule, PluginsModule] }).compile();
    app = module.createNestApplication();
    await app.init();
  });
  afterAll(async () => {
    await app.close();
    if (previous === undefined) delete process.env.AMADEUS_DASHBOARD_DB_PATH;
    else process.env.AMADEUS_DASHBOARD_DB_PATH = previous;
  });

  const server = () => app.getHttpServer();

  it('GET /plugins/marketplaces is the list of lists, not a plugin', async () => {
    const res = await request(server()).get('/plugins/marketplaces').expect(200);
    expect(res.body).toEqual([]);
  });

  it('DELETE /plugins/marketplaces/:id and POST .../refresh talk about lists', async () => {
    const del = await request(server()).delete('/plugins/marketplaces/nope').expect(404);
    expect(del.body.message).toBe('Liste bulunamadı.');
    const refresh = await request(server()).post('/plugins/marketplaces/nope/refresh').expect(404);
    expect(refresh.body.message).toBe('Liste bulunamadı.');
  });

  it('POST /plugins/marketplaces asks for a source', async () => {
    const res = await request(server()).post('/plugins/marketplaces').send({}).expect(400);
    expect(res.body.message).toMatch(/source/);
  });

  it('plugin routes keep working beside them', async () => {
    expect((await request(server()).get('/plugins').expect(200)).body).toEqual([]);
    expect((await request(server()).delete('/plugins/nope').expect(404)).body.message).toContain('Eklenti bulunamadı');
    expect((await request(server()).get('/plugins/nope/summary').expect(404)).body.message).toContain('Eklenti bulunamadı');
    expect((await request(server()).post('/plugins/nope/check-update').expect(404)).body.message).toContain('Eklenti bulunamadı');
    // A plugin that happens to be called "marketplaces" is still a plugin route.
    expect((await request(server()).get('/plugins/marketplaces/summary').expect(404)).body.message).toContain('Eklenti bulunamadı');
  });

  it('refuses a body with a source and a selection', async () => {
    const res = await request(server()).post('/plugins/inspect').send({ source: 'https://example.com/a/b.git', selection: ['x'] }).expect(400);
    expect(res.body.message).toMatch(/Beklenmeyen/);
    await request(server()).post('/plugins/inspect').send({ marketplace_id: 'nope', plugin: 'x' }).expect(404);
  });
});
