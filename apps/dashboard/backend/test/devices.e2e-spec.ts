import { INestApplication, Logger } from '@nestjs/common';
import { Test, TestingModule } from '@nestjs/testing';
import { eq } from 'drizzle-orm';
import request from 'supertest';
import { App } from 'supertest/types';
import { AppModule } from '../src/app.module';
import { DB } from '../src/db/database.module';
import type { DrizzleDb } from '../src/db/client';
import { devices, ruleAuditLog } from '../src/db/schema';

interface EnrolledResponse {
  device: { id: string; name: string; platform: string; created_at: string };
  token: string;
  token_notice: string;
}

interface RuleResponse {
  id: number;
}

interface DeviceView {
  id: string;
  name: string;
}

describe('Devices (e2e)', () => {
  let app: INestApplication<App>;
  let db: DrizzleDb;
  const legacyToken = 'test-legacy-token';

  beforeEach(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacyToken;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    const moduleFixture: TestingModule = await Test.createTestingModule({
      imports: [AppModule],
    }).compile();
    app = moduleFixture.createNestApplication();
    await app.init();
    db = moduleFixture.get<DrizzleDb>(DB);
  });

  afterEach(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    jest.restoreAllMocks();
    await app.close();
  });

  async function enroll(name = "Ada'nin telefonu") {
    const enrollment = await request(app.getHttpServer())
      .post('/devices/enrollments')
      .set('Authorization', `Bearer ${legacyToken}`)
      .expect(201);
    return request(app.getHttpServer())
      .post('/devices/enroll')
      .send({
        code: (enrollment.body as { code: string }).code,
        name,
        platform: 'ios',
      })
      .expect(200);
  }

  it('enrolls publicly, accepts the device token, and never lists secrets', async () => {
    await request(app.getHttpServer()).post('/devices/enrollments').expect(401);
    const enrolled = (await enroll()).body as EnrolledResponse;
    expect(enrolled.token).toMatch(/^amd_[a-f0-9]{16}_[A-Za-z0-9_-]{43}$/);
    expect(enrolled.token_notice).toContain('yalnızca bir kez');

    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${enrolled.token}`)
      .expect(200);
    await request(app.getHttpServer())
      .get('/devices')
      .set('Authorization', `Bearer ${enrolled.token}`)
      .expect(200)
      .expect((response) => {
        const device = (response.body as DeviceView[]).find(
          (row) => row.id === enrolled.device.id,
        );
        expect(device).toBeDefined();
        if (!device) return;
        expect(device.name).toBe("Ada'nin telefonu");
        expect(device).not.toHaveProperty('token');
        expect(device).not.toHaveProperty('token_hash');
      });

    const stored = db
      .select()
      .from(devices)
      .where(eq(devices.id, enrolled.device.id))
      .get();
    expect(JSON.stringify(stored)).not.toContain(enrolled.token);
  });

  it('rejects malformed and unknown device tokens', async () => {
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', 'Bearer amd_broken')
      .expect(401);
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer amd_aaaaaaaaaaaaaaaa_${'A'.repeat(43)}`)
      .expect(401);
  });

  it('makes revocation effective on the next request', async () => {
    const enrolled = (await enroll()).body as EnrolledResponse;
    await request(app.getHttpServer())
      .delete(`/devices/${enrolled.device.id}`)
      .set('Authorization', `Bearer ${legacyToken}`)
      .expect(200);
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${enrolled.token}`)
      .expect(401);
  });

  it('keeps explicit legacy access with an off switch and requires auth without it', async () => {
    const warning = jest.spyOn(Logger.prototype, 'warn').mockImplementation();
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${legacyToken}`)
      .expect(200);
    expect(warning).toHaveBeenCalledTimes(1);

    const enrolled = (await enroll()).body as EnrolledResponse;
    process.env.AMADEUS_LEGACY_TOKEN = 'off';
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${legacyToken}`)
      .expect(401);

    delete process.env.AMADEUS_TASKS_TOKEN;
    await request(app.getHttpServer()).get('/tasks').expect(401);
    await request(app.getHttpServer())
      .get('/tasks')
      .set('Authorization', `Bearer ${enrolled.token}`)
      .expect(200);
  });

  it('records device and legacy identity for manual runs and rule mutations', async () => {
    const enrolled = (await enroll('Pocket Hera')).body as EnrolledResponse;
    const ruleResponse = await request(app.getHttpServer())
      .post('/rules')
      .set('Authorization', `Bearer ${enrolled.token}`)
      .send({
        name: 'Phone rule',
        enabled: true,
        trigger_kind: 'event',
        trigger_config: { type: 'event', name: 'phone.test' },
        prompt: 'Run from phone',
        mode: 'single',
        timezone: 'Europe/Istanbul',
      })
      .expect(201);
    const rule = ruleResponse.body as RuleResponse;

    await request(app.getHttpServer())
      .post(`/rules/${rule.id}/run`)
      .set('Authorization', `Bearer ${enrolled.token}`)
      .set('Idempotency-Key', 'phone-run')
      .expect(201)
      .expect((response) => {
        const body = response.body as {
          run: { origin: string; detail: Record<string, unknown> };
        };
        expect(body.run.origin).toBe('Pocket Hera');
        expect(body.run.detail).toMatchObject({
          actor_id: enrolled.device.id,
          actor_kind: 'device',
        });
      });

    await request(app.getHttpServer())
      .delete(`/rules/${rule.id}`)
      .set('Authorization', `Bearer ${legacyToken}`)
      .expect(200);
    expect(
      db
        .select()
        .from(ruleAuditLog)
        .where(eq(ruleAuditLog.rule_id, rule.id))
        .all(),
    ).toMatchObject([
      { action: 'create', actor_name: 'Pocket Hera' },
      { action: 'delete', actor_name: 'legacy' },
    ]);
  });
});
