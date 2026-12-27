import { AuthService } from '../src/auth/auth.service';
import { Test, TestingModule } from '@nestjs/testing';
import { INestApplication } from '@nestjs/common';
import request from 'supertest';
import { App } from 'supertest/types';
import { AppModule } from './../src/app.module';
import { REVIEW_PENDING } from '../src/tasks/task-review-markers';

describe('Tasks (e2e)', () => {
  let app: INestApplication<App>;
  let sessionToken: string;

  beforeEach(async () => {
    const moduleFixture: TestingModule = await Test.createTestingModule({
      imports: [AppModule],
    }).compile();

    const auth = moduleFixture.get(AuthService);
    const credentials = {
      username: 'manual',
      password: 'test account password',
    };
    sessionToken = (
      auth.setupRequired() ? auth.setup(credentials) : auth.login(credentials)
    ).token;
    app = moduleFixture.createNestApplication();
    await app.listen(0, '127.0.0.1');
  });

  afterEach(async () => {
    await app.close();
  });

  it('GET /tasks returns an empty array on a fresh database', async () => {
    const res = await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200);
    expect(res.body).toEqual([]);
  });

  it('full lifecycle: create, claim, heartbeat, owner report to done', async () => {
    const create = await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ prompt: 'say hello' })
      .expect(201);

    const id = create.body.id;
    expect(create.body.status).toBe('pending');
    expect(create.body.session_id).toEqual(expect.any(String));

    await request(app.getHttpServer())
      .get('/tasks?status=pending')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200)
      .expect((res) => {
        expect(res.body.map((t: { id: number }) => t.id)).toContain(id);
      });

    await request(app.getHttpServer())
      .post('/tasks/claim')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ runner_id: 'mac-1', runner_label: "Ada'nin MacBook'u" })
      .expect(200)
      .expect((res) => {
        expect(res.body.status).toBe('running');
        expect(res.body.runner_id).toBe('mac-1');
      });

    await request(app.getHttpServer())
      .post(`/tasks/${id}/heartbeat`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ runner_id: 'mac-1' })
      .expect(201);

    await request(app.getHttpServer())
      .patch(`/tasks/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({
        status: 'done',
        assigned_agent_id: 'hera',
        account_id: 'claude-1',
        output: 'hello from hera',
        runner_id: 'mac-1',
      })
      .expect(200)
      .expect((res) => {
        // An owner's "done" report is not completion: the result waits for an
        // independent review (POST /tasks/:id/review), so it parks as paused.
        expect(res.body.status).toBe('paused');
        expect(res.body.error_message).toBe(REVIEW_PENDING);
        expect(res.body.output).toBe('hello from hera');
        expect(res.body.completed_at).toBeNull();
      });

    await request(app.getHttpServer())
      .get(`/tasks/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200)
      .expect((res) => {
        expect(res.body.status).toBe('paused');
        expect(res.body.error_message).toBe(REVIEW_PENDING);
      });

    // The owner's own session may review (services may not), but not a result
    // it has not seen: the timestamp has to be the current one.
    await request(app.getHttpServer())
      .post(`/tasks/${id}/review`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ accepted: true, evidence: 'looked at it', expected_updated_at: '' })
      .expect(409);
  });

  it('parallel claims have exactly one winner and empty claims return 204', async () => {
    const created = await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ prompt: 'execute once' })
      .expect(201);

    const claims = await Promise.all(
      Array.from({ length: 12 }, (_, index) =>
        request(app.getHttpServer())
          .post('/tasks/claim')
          .set('Authorization', `Bearer ${sessionToken}`)
          .send({
            runner_id: `runner-${index}`,
            runner_label: `Runner ${index}`,
          }),
      ),
    );
    const winners = claims.filter((response) => response.status === 200);
    const empty = claims.filter((response) => response.status === 204);

    expect(winners).toHaveLength(1);
    expect(winners[0].body.id).toBe(created.body.id);
    expect(empty).toHaveLength(11);
  });

  it('rejects PATCH pending -> running and a non-owner report with 409', async () => {
    const created = await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ prompt: 'owned task' })
      .expect(201);

    await request(app.getHttpServer())
      .patch(`/tasks/${created.body.id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ status: 'running' })
      .expect(409);
    await request(app.getHttpServer())
      .post('/tasks/claim')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ runner_id: 'owner', runner_label: 'Owner' })
      .expect(200);
    await request(app.getHttpServer())
      .patch(`/tasks/${created.body.id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ status: 'done', runner_id: 'stranger' })
      .expect(409);
    await request(app.getHttpServer())
      .patch(`/tasks/${created.body.id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ status: 'done', runner_id: 'owner' })
      .expect(200);
  });

  it('returns a warning for complex bash pre-approval without rejecting the task', async () => {
    await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({
        prompt: 'night task',
        pre_approved: ['bash:git status && git log'],
      })
      .expect(201)
      .expect((res) => {
        expect(res.body.status).toBe('pending');
        expect(res.body.pre_approved).toEqual(['bash:git status && git log']);
        expect(res.body.warnings).toHaveLength(1);
      });
  });

  it('POST /tasks with a missing prompt returns 400', async () => {
    await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({})
      .expect(400);
  });

  it('GET /tasks/:id for an unknown id returns 404', async () => {
    await request(app.getHttpServer())
      .get('/tasks/999999')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(404);
  });

  it('GET /tasks/:id with a non-numeric id returns 400', async () => {
    await request(app.getHttpServer())
      .get('/tasks/not-a-number')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(400);
  });

  it('PATCH /tasks/:id with an unknown status returns 400', async () => {
    const create = await request(app.getHttpServer())
      .post('/tasks')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ prompt: 'x' })
      .expect(201);

    await request(app.getHttpServer())
      .patch(`/tasks/${create.body.id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ status: 'bogus' })
      .expect(400);
  });
});

describe('Tasks auth (e2e)', () => {
  let app: INestApplication<App>;

  beforeEach(async () => {
    process.env.AMADEUS_TASKS_TOKEN = 'test-secret-token';
    const moduleFixture: TestingModule = await Test.createTestingModule({
      imports: [AppModule],
    }).compile();

    app = moduleFixture.createNestApplication();
    await app.init();
  });

  afterEach(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    await app.close();
  });

  it('rejects requests with no Authorization header', async () => {
    await request(app.getHttpServer()).get('/tasks').expect(401);
  });

  it('rejects requests with the wrong token', async () => {
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', 'Bearer wrong-token')
      .expect(401);
  });

  it('accepts requests with the correct token', async () => {
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', 'Bearer test-secret-token')
      .expect(200);
  });

  // Amadeus#7 puts the whole app (not just /tasks) on an internet-reachable
  // VPS instance - projects/github-auth/memory have no guard of their own,
  // so the auth has to be global (AppModule's APP_GUARD) or these would be
  // wide open on that instance.
  it('also guards other controllers that have no guard of their own', async () => {
    await request(app.getHttpServer()).get('/projects').expect(401);
    await request(app.getHttpServer())
      .get('/projects')
      .set('Authorization', 'Bearer test-secret-token')
      .expect(200);
  });
});
