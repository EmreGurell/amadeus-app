import type { INestApplication } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AuthService } from '../auth/auth.service';
import { createDb, type DrizzleDb } from '../db/client';
import { DevicesService } from '../devices/devices.service';
import { TasksAuthGuard } from '../tasks/tasks-auth.guard';
import { ApnsChannel } from './apns-channel';
import { ApnsController } from './apns.controller';

// Through the real guard, with real credentials: only the owner's session may
// read or change the Apple setup.
describe('ApnsController: who may call (Apple)', () => {
  const legacy = 'test-legacy-token';
  const reviewer = 'test-reviewer-token';
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let owner: string;
  let device: string;
  const channel = {
    status: jest.fn(() => ({ configured: false, source: null, devices: 0 })),
    configure: jest.fn(() => ({ configured: true, source: 'settings', devices: 0 })),
    clear: jest.fn(),
    test: jest.fn(() => Promise.resolve({ ok: true })),
  };
  const routes = [
    ['status', 'get', '/push/apns'],
    ['configure', 'put', '/push/apns'],
    ['clear', 'delete', '/push/apns'],
    ['test', 'post', '/push/apns/test'],
  ] as const;

  beforeAll(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacy;
    process.env.AMADEUS_REVIEWER_TOKEN = reviewer;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    db = createDb(':memory:');
    const devices = new DevicesService(db);
    const auth = new AuthService(db);
    owner = auth.setup({
      username: 'owner',
      password: 'correct horse battery',
    }).token;
    device = devices.enroll({
      code: devices.createEnrollment().code,
      name: 'Test phone',
      platform: 'ios',
    }).token;
    const module = await Test.createTestingModule({
      controllers: [ApnsController],
      providers: [
        { provide: ApnsChannel, useValue: channel },
        { provide: DevicesService, useValue: devices },
        { provide: AuthService, useValue: auth },
        { provide: APP_GUARD, useClass: TasksAuthGuard },
      ],
    }).compile();
    module.useLogger(false);
    app = module.createNestApplication();
    await app.init();
  });
  beforeEach(() => jest.clearAllMocks());
  afterAll(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    delete process.env.AMADEUS_REVIEWER_TOKEN;
    await app.close();
    db.$client.close();
  });

  const send = (
    method: 'get' | 'post' | 'put' | 'delete',
    path: string,
    token?: string,
  ) => {
    const call = request(app.getHttpServer())[method](path);
    if (token) void call.set('Authorization', `Bearer ${token}`);
    return method === 'get'
      ? call
      : call.send({
          bot_token: 'PRIVATEKEYAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA',
          chat_id: '12345',
        });
  };

  it.each(routes)('%s takes the owner session only', async (name, method, path) => {
    // paired phone, service / runner token, reviewer bearer
    for (const token of [device, legacy, reviewer]) {
      const refused = await send(method, path, token);
      expect(refused.status).toBe(token === reviewer ? 401 : 403);
      expect(refused.text).not.toContain('PRIVATEKEY');
    }
    expect((await send(method, path)).status).toBe(401);
    expect(channel[name]).not.toHaveBeenCalled();
    expect((await send(method, path, owner)).status).toBeLessThan(300);
    expect(channel[name]).toHaveBeenCalledTimes(1);
  });
});

describe('ApnsController: body limit', () => {
  it('refuses a body over 8 KB with 413', async () => {
    const db = createDb(':memory:');
    const auth = new AuthService(db);
    const owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
    const module = await Test.createTestingModule({
      controllers: [ApnsController],
      providers: [
        { provide: ApnsChannel, useValue: { configure: jest.fn() } },
        { provide: DevicesService, useValue: new DevicesService(db) },
        { provide: AuthService, useValue: auth },
        { provide: APP_GUARD, useClass: TasksAuthGuard },
      ],
    }).compile();
    module.useLogger(false);
    const app = module.createNestApplication();
    await app.init();
    const response = await request(app.getHttpServer())
      .put('/push/apns')
      .set('Authorization', `Bearer ${owner}`)
      .send({ key_p8: 'x'.repeat(9000), key_id: 'ABC123DEFG', team_id: 'TEAM123456' });
    expect(response.status).toBe(413);
    await app.close();
    db.$client.close();
  });
});
