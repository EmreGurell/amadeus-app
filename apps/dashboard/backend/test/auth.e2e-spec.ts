import type { INestApplication } from '@nestjs/common';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AppModule } from '../src/app.module';
import { createDb, type DrizzleDb } from '../src/db/client';
import { DB } from '../src/db/database.module';

describe('Account authentication without a service token (e2e)', () => {
  let app: INestApplication<App>;
  let db: DrizzleDb;
  const credentials = { username: 'owner', password: 'test account password' };
  const previousToken = process.env.AMADEUS_TASKS_TOKEN;

  beforeEach(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    db = createDb(':memory:');
    const module = await Test.createTestingModule({ imports: [AppModule] })
      .overrideProvider(DB)
      .useValue(db)
      .compile();
    app = module.createNestApplication();
    await app.init();
  });

  afterEach(async () => {
    await app.close();
    db.$client.close();
    if (previousToken === undefined) delete process.env.AMADEUS_TASKS_TOKEN;
    else process.env.AMADEUS_TASKS_TOKEN = previousToken;
  });

  it('requires a session before and after setup, accepts login, and rejects logout sessions', async () => {
    await request(app.getHttpServer())
      .get('/auth/status')
      .expect(200)
      .expect({ setup_required: true });
    await request(app.getHttpServer()).get('/').expect(401);
    await request(app.getHttpServer()).get('/auth/me').expect(401);
    await request(app.getHttpServer()).post('/auth/logout').expect(401);
    const setup = await request(app.getHttpServer())
      .post('/auth/setup')
      .send(credentials)
      .expect(201);
    await request(app.getHttpServer())
      .get('/auth/status')
      .expect(200)
      .expect({ setup_required: false });
    await request(app.getHttpServer())
      .post('/auth/setup')
      .send(credentials)
      .expect(409);
    await request(app.getHttpServer()).get('/tasks').expect(401);
    await request(app.getHttpServer())
      .get('/auth/me')
      .set('Authorization', `Bearer ${setup.body.token}`)
      .expect(200)
      .expect((res) =>
        expect(res.body).toMatchObject({ kind: 'user', name: 'owner' }),
      );
    await request(app.getHttpServer())
      .post('/auth/login')
      .send({ ...credentials, password: 'incorrect password' })
      .expect(401);
    const login = await request(app.getHttpServer())
      .post('/auth/login')
      .send(credentials)
      .expect(200);
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${login.body.token}`)
      .expect(200);
    await request(app.getHttpServer())
      .post('/auth/logout')
      .set('Authorization', `Bearer ${login.body.token}`)
      .expect(204);
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${login.body.token}`)
      .expect(401);
  });

  it.each([
    'Forwarded',
    'X-Forwarded-For',
    'X-Forwarded-Host',
    'X-Forwarded-Proto',
    'X-Real-IP',
  ])(
    'refuses first-account setup through %s on a loopback connection',
    async (header) => {
      await request(app.getHttpServer())
        .post('/auth/setup')
        .set(header, '')
        .send(credentials)
        .expect(403)
        .expect((res) => expect(res.body.message).toContain('proxy'));
      await request(app.getHttpServer())
        .get('/auth/status')
        .expect(200)
        .expect({ setup_required: true });
      await request(app.getHttpServer())
        .post('/auth/setup')
        .send(credentials)
        .expect(201);
    },
  );
});
