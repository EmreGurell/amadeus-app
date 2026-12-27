import { AuthService } from '../src/auth/auth.service';
import { Test, TestingModule } from '@nestjs/testing';
import { INestApplication } from '@nestjs/common';
import request from 'supertest';
import { App } from 'supertest/types';
import { AppModule } from './../src/app.module';

describe('Projects (e2e)', () => {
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
    await app.init();
  });

  afterEach(async () => {
    await app.close();
  });

  it('a new installation starts without projects', async () => {
    const res = await request(app.getHttpServer())
      .get('/projects')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200);
    expect(res.body).toEqual([]);
  });

  it('full CRUD lifecycle', async () => {
    const create = await request(app.getHttpServer())
      .post('/projects')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({
        name: 'New Project',
        repo_path: '~/new',
        vault_note: 'Projects/New',
      })
      .expect(201);

    const id = create.body.id;
    expect(create.body.name).toBe('New Project');

    await request(app.getHttpServer())
      .get(`/projects/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200)
      .expect((res) => {
        expect(res.body.repo_path).toBe('~/new');
      });

    await request(app.getHttpServer())
      .put(`/projects/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ repo_path: '~/renamed' })
      .expect(200)
      .expect((res) => {
        expect(res.body.repo_path).toBe('~/renamed');
        expect(res.body.name).toBe('New Project');
      });

    await request(app.getHttpServer())
      .delete(`/projects/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(200);
    await request(app.getHttpServer())
      .get(`/projects/${id}`)
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(404);
  });

  it('POST /projects with a missing field returns 400', async () => {
    await request(app.getHttpServer())
      .post('/projects')
      .set('Authorization', `Bearer ${sessionToken}`)
      .send({ name: 'X' })
      .expect(400);
  });

  it('GET /projects/:id for an unknown id returns 404', async () => {
    await request(app.getHttpServer())
      .get('/projects/999999')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(404);
  });

  it('GET /projects/:id with a non-numeric id returns 400', async () => {
    await request(app.getHttpServer())
      .get('/projects/not-a-number')
      .set('Authorization', `Bearer ${sessionToken}`)
      .expect(400);
  });
});
