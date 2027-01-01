import type { INestApplication } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { Test } from '@nestjs/testing';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AuthService } from '../auth/auth.service';
import { createDb, type DrizzleDb } from '../db/client';
import { DevicesService } from '../devices/devices.service';
import { TasksAuthGuard } from '../tasks/tasks-auth.guard';
import { AccountsController } from './accounts.controller';
import { AccountsService } from './accounts.service';

// Through the real guard, with real credentials (H3.1c).
describe('AccountsController: who may write', () => {
  const legacy = 'test-legacy-token';
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let owner: string;
  let device: string;
  const service = {
    list: jest.fn(() => []),
    get: jest.fn(() => ({ id: 'a' })),
    usage: jest.fn(() => ({})),
    providers: jest.fn(() => ({})),
    pollLogin: jest.fn(() => ({})),
    create: jest.fn(() => ({ id: 'a' })),
    update: jest.fn(() => ({ id: 'a' })),
    remove: jest.fn(() => Promise.resolve()),
    startLogin: jest.fn(() => ({})),
    cancelLogin: jest.fn(() => ({})),
    sendLoginCode: jest.fn(() => ({})),
    finalizeLogin: jest.fn(() => ({})),
  };
  const writes = [
    ['create', 'post', '/accounts'],
    ['update', 'put', '/accounts/a'],
    ['remove', 'delete', '/accounts/a'],
    ['startLogin', 'post', '/accounts/login'],
    ['cancelLogin', 'post', '/accounts/login/s/cancel'],
    ['sendLoginCode', 'post', '/accounts/login/s/code'],
    ['finalizeLogin', 'post', '/accounts/login/s/finalize'],
  ] as const;
  const reads = [
    ['list', '/accounts'],
    ['get', '/accounts/a'],
    ['usage', '/accounts/usage'],
    ['providers', '/accounts/providers'],
    ['pollLogin', '/accounts/login/s'],
  ] as const;

  beforeAll(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacy;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    db = createDb(':memory:');
    const devices = new DevicesService(db);
    const auth = new AuthService(db);
    owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
    device = devices.enroll({ code: devices.createEnrollment().code, name: 'Test phone', platform: 'ios' }).token;
    const module = await Test.createTestingModule({
      controllers: [AccountsController],
      providers: [
        { provide: AccountsService, useValue: service },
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
    await app.close();
    db.$client.close();
  });

  const send = (method: 'get' | 'post' | 'put' | 'delete', path: string, token?: string) => {
    const call = request(app.getHttpServer())[method](path);
    if (token) void call.set('Authorization', `Bearer ${token}`);
    return method === 'get' ? call : call.send({ id: 'a', brand: 'openrouter', api_key: 'sk-gizli' });
  };

  it.each(writes)('%s takes the owner session', async (name, method, path) => {
    for (const token of [device, legacy]) {
      const refused = await send(method, path, token);
      expect(refused.status).toBe(403);
      expect(refused.text).not.toContain('sk-gizli');
    }
    expect((await send(method, path)).status).toBe(401);
    expect(service[name]).not.toHaveBeenCalled();
    expect((await send(method, path, owner)).status).toBeLessThan(300);
    expect(service[name]).toHaveBeenCalledTimes(1);
  });

  it.each(reads)('%s stays open to devices and the service token', async (name, path) => {
    for (const token of [device, legacy, owner]) {
      expect((await send('get', path, token)).status).toBe(200);
    }
    expect(service[name]).toHaveBeenCalledTimes(3);
  });
});
