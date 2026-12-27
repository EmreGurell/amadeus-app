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
import { AccountsService, isPublicHostname, type AccountView } from './accounts.service';

// What a paired phone reads of an account, through the real guard with real
// credentials (H3.1d-3). Every other caller reads the service's answer as is.
describe('AccountsController: what a phone reads', () => {
  const legacy = 'test-legacy-token';
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let owner: string;
  const tokens: Record<string, string> = {};

  const at = new Date('2026-12-01T10:00:00.000Z');
  const row = (over: Partial<AccountView>): AccountView => ({
    id: 'x',
    brand: 'claude',
    config_env: null,
    config_path: null,
    command: 'claude',
    active: true,
    model: null,
    local: false,
    auth: 'subscription-cli',
    secret_ref: null,
    base_url: null,
    created_at: at,
    updated_at: at,
    gateway_synced: true,
    in_cooldown: false,
    cooldown_until: null,
    ...over,
  });
  const views: AccountView[] = [
    row({ id: 'claude-1', config_env: 'CLAUDE_CONFIG_DIR', config_path: '/srv/amadeus/accounts/claude-1', model: 'opus' }),
    row({
      id: 'or-1', brand: 'openrouter', command: 'openrouter', auth: 'api-key', model: 'openai/gpt-5',
      secret_ref: 'gateway-key:0123456789abcdef0123456789abcdef', base_url: 'https://user@llm.internal.example:8443/v1/private?team=x',
    }),
    row({ id: 'ds-1', brand: 'deepseek', command: 'deepseek', auth: 'api-key', secret_ref: 'gateway-key:ffff', active: false }),
    row({ id: 'lm-1', brand: 'lmstudio', command: 'lmstudio', local: true, base_url: 'not a url' }),
    row({ id: 'ol-1', brand: 'ollama', command: 'ollama', local: true, in_cooldown: true, cooldown_until: '2026-12-01T11:00:00Z' }),
    // The catalog's own URL is a loopback one.
    row({ id: 'lm-2', brand: 'lmstudio', command: 'lmstudio', local: true }),
    row({ id: 'lm-3', brand: 'lmstudio', command: 'lmstudio', local: true, base_url: 'http://localhost:1234/v1' }),
    row({ id: 'oc-1', brand: 'openai-compat', command: 'openai-compat', local: true, base_url: 'http://10.0.0.5:8000/v1' }),
    row({ id: 'oc-2', brand: 'openai-compat', command: 'openai-compat', local: true, base_url: 'http://127.0.0.1:1234/v1' }),
    row({ id: 'or-2', brand: 'openrouter', command: 'openrouter', auth: 'api-key', base_url: 'https://OpenRouter.ai/api/v1' }),
    row({ id: 'ms-1', brand: 'moonshot', command: 'moonshot', auth: 'api-key', base_url: 'https://api.other-llm.com/v1' }),
  ];
  const service = {
    list: jest.fn(() => Promise.resolve(views)),
    get: jest.fn((id: string) => Promise.resolve(views.find((v) => v.id === id))),
    create: jest.fn(() => ({ id: 'a' })),
    update: jest.fn(() => ({ id: 'a' })),
    remove: jest.fn(() => Promise.resolve()),
  };

  beforeAll(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacy;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    db = createDb(':memory:');
    const devices = new DevicesService(db);
    const auth = new AuthService(db);
    owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
    for (const platform of ['ios', 'android', 'desktop', 'cli', 'other']) {
      tokens[platform] = devices.enroll({ code: devices.createEnrollment().code, name: platform, platform }).token;
    }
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

  const get = (path: string, token: string) =>
    request(app.getHttpServer()).get(path).set('Authorization', `Bearer ${token}`);

  it('gives the owner session, the gateway credential and desktop / cli devices the same bytes as before', async () => {
    const before = JSON.stringify(views);
    for (const token of [owner, legacy, tokens.other, tokens.desktop, tokens.cli]) {
      const res = await get('/accounts', token);
      expect(res.status).toBe(200);
      expect(res.text).toBe(before);
      const one = await get('/accounts/or-1', token);
      expect(one.text).toBe(JSON.stringify(views[1]));
    }
  });

  it.each(['ios', 'android'])('leaves the key ref, paths, the full URL and any own or local host out for a %s device', async (platform) => {
    const res = await get('/accounts', tokens[platform]);
    expect(res.status).toBe(200);
    for (const leak of [
      'gateway-key', '/srv/amadeus', 'CLAUDE_CONFIG_DIR', 'user@', '/v1/private', 'team=x', '8443', 'not a url',
      'llm.internal', '10.0.0.5', '127.0.0.1', 'localhost', 'other-llm', 'moonshot.ai',
    ]) {
      expect(res.text).not.toContain(leak);
    }
    const body = res.body as Record<string, unknown>[];
    expect(body.map((a) => Object.keys(a).sort())).toEqual(
      views.map(() => [
        'active', 'auth', 'brand', 'cooldown_until', 'created_at', 'endpoint_custom', 'endpoint_host', 'gateway_synced', 'id',
        'in_cooldown', 'local', 'model', 'updated_at',
      ]),
    );
    expect(body).toEqual([
      expect.objectContaining({ id: 'claude-1', brand: 'claude', active: true, model: 'opus', endpoint_host: null, endpoint_custom: false }),
      // An own URL on an internal DNS name: custom, no host.
      expect.objectContaining({ id: 'or-1', brand: 'openrouter', model: 'openai/gpt-5', auth: 'api-key', endpoint_host: null, endpoint_custom: true }),
      // No URL of its own: the api brand's public catalog host.
      expect.objectContaining({ id: 'ds-1', active: false, endpoint_host: 'api.deepseek.com', endpoint_custom: false }),
      // An unparsable own URL: custom, no host.
      expect.objectContaining({ id: 'lm-1', local: true, endpoint_host: null, endpoint_custom: true }),
      expect.objectContaining({ id: 'ol-1', in_cooldown: true, cooldown_until: '2026-12-01T11:00:00Z', endpoint_host: null, endpoint_custom: false }),
      // The catalog's default is loopback: no host, even when the own URL repeats it.
      expect.objectContaining({ id: 'lm-2', endpoint_host: null, endpoint_custom: false }),
      expect.objectContaining({ id: 'lm-3', endpoint_host: null, endpoint_custom: false }),
      // A private IP and a loopback IP of its own (a brand with no catalog URL).
      expect.objectContaining({ id: 'oc-1', endpoint_host: null, endpoint_custom: true }),
      expect.objectContaining({ id: 'oc-2', endpoint_host: null, endpoint_custom: true }),
      // An own URL on the catalog's host is the catalog's.
      expect.objectContaining({ id: 'or-2', endpoint_host: 'openrouter.ai', endpoint_custom: false }),
      // A public host other than the catalog's is still the account's own.
      expect.objectContaining({ id: 'ms-1', endpoint_host: null, endpoint_custom: true }),
    ]);

    const one = await get('/accounts/or-1', tokens[platform]);
    expect(one.status).toBe(200);
    expect(one.text).not.toContain('gateway-key');
    expect(one.text).not.toContain('llm.internal');
    expect(one.body).toEqual(expect.objectContaining({ id: 'or-1', endpoint_host: null, endpoint_custom: true }));
    expect(one.body).not.toHaveProperty('base_url');
  });

  it('counts only public domain names as public hosts', () => {
    for (const host of ['openrouter.ai', 'api.deepseek.com', 'api.moonshot.ai']) expect(isPublicHostname(host)).toBe(true);
    for (const host of [
      'localhost', 'llm', '127.0.0.1', '10.0.0.5', '192.168.1.2', '[::1]', '::1', 'llm.local', 'gpu.internal',
      'box.lan', 'a.home.arpa', 'x.localhost', 'llm.internal.example', 'llm.internal.example.corp', '', 'a..b', '-a.com',
    ]) {
      expect(isPublicHostname(host)).toBe(false);
    }
  });

  it('keeps writes closed to a phone', async () => {
    for (const [method, path] of [['post', '/accounts'], ['put', '/accounts/or-1'], ['delete', '/accounts/or-1']] as const) {
      const res = await request(app.getHttpServer())[method](path)
        .set('Authorization', `Bearer ${tokens.ios}`)
        .send({ id: 'a', brand: 'openrouter', api_key: 'sk-gizli' });
      expect(res.status).toBe(403);
      expect(res.text).not.toContain('sk-gizli');
    }
    expect(service.create).not.toHaveBeenCalled();
    expect(service.update).not.toHaveBeenCalled();
    expect(service.remove).not.toHaveBeenCalled();
  });
});
