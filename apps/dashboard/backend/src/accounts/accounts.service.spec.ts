import { mkdtempSync, writeFileSync } from 'fs';
import { tmpdir } from 'os';
import { join } from 'path';
import { BadGatewayException, BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { AccountsService } from './accounts.service';

describe('AccountsService', () => {
  let db: DrizzleDb;
  let service: AccountsService;
  let events: EventsService;
  let fetchMock: jest.Mock;

  beforeEach(() => {
    db = createDb(':memory:'); // fresh, unseeded schema per test
    events = new EventsService(db);
    service = new AccountsService(db, events);
    // Default: ok for push calls (which don't read the body) and an empty
    // status list for list()/get()'s gateway enrichment call.
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200, json: async () => [] });
    global.fetch = fetchMock as unknown as typeof fetch;
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
  });

  it('list() returns an empty array on a fresh database', async () => {
    expect(await service.list()).toEqual([]);
  });

  it('list() enriches DB rows with the gateway live cooldown status', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama', model: 'qwen3:8b' });
    fetchMock.mockResolvedValue({
      ok: true,
      status: 200,
      json: async () => [{ id: 'ollama-1', in_cooldown: true, cooldown_until: '2026-08-24T20:00:00Z' }],
    });

    const rows = await service.list();

    expect(rows).toHaveLength(1);
    expect(rows[0].in_cooldown).toBe(true);
    expect(rows[0].cooldown_until).toBe('2026-08-24T20:00:00Z');
  });

  it('list() still returns DB rows (without cooldown badges) when the gateway is unreachable', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });
    fetchMock.mockRejectedValue(new Error('connection refused'));

    const rows = await service.list();

    expect(rows).toHaveLength(1);
    expect(rows[0].in_cooldown).toBe(false);
    expect(rows[0].cooldown_until).toBeNull();
  });

  it('usage() proxies GET /v1/accounts/usage without turning missing cost into zero', async () => {
    const payload = {
      date: '2026-09-19',
      accounts: [
        {
          id: 'codex-1',
          brand: 'codex',
          active: true,
          in_cooldown: false,
          cooldown_until: null,
          attempt_count: 2,
          input_tokens: 8,
          output_tokens: 1,
          cost_complete: false,
          provider_quota_known: false,
        },
      ],
    };
    fetchMock.mockResolvedValue({ ok: true, status: 200, json: async () => payload });

    const got = await service.usage();

    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/accounts/usage', { headers: {} });
    expect(got.accounts[0].cost_usd).toBeNull();
    expect(got.accounts[0].provider_quota_known).toBe(false);
    expect(got.accounts[0].attempt_count).toBe(2);
  });

  it('usage() preserves real provider windows, state, freshness and refresh query', async () => {
    const quota = {
      provider_quota_known: true,
      windows: [{ kind: 'weekly_model', percent_used: 38, resets_at: '2026-10-20T01:00:00Z', window_minutes: 10080, label: 'Sonnet' }],
      quota_state: 'auth_expired',
      quota_updated_at: '2026-10-19T01:00:00Z',
      quota_message: 'CLI ile yeniden giriş gerekebilir',
      stale: true,
    };
    fetchMock.mockResolvedValue({ ok: true, json: async () => ({ date: '2026-10-19', accounts: [{ id: 'fixture', brand: 'claude', ...quota }] }) });
    const got = await service.usage(true);
    expect(got.accounts[0]).toMatchObject(quota);
    expect(fetchMock).toHaveBeenCalledWith('http://localhost:8080/v1/accounts/usage?refresh=true', { headers: {} });
  }, 5000);

  it('usage() throws when the gateway is unreachable rather than returning empty usage', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'boom' });

    await expect(service.usage()).rejects.toThrow('Gateway rejected accounts usage (500)');
  });

  it('usage() does not echo a failed gateway response body', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 500, text: async () => 'private-provider-body' });
    await expect(service.usage()).rejects.toThrow(/^Gateway rejected accounts usage \(500\)$/);
  }, 5000);

  it('create() inserts a local-brand account, syncs to the gateway, and returns it', async () => {
    const view = await service.create({ id: 'ollama-1', brand: 'ollama', model: 'qwen3:8b' });

    expect(view.id).toBe('ollama-1');
    expect(view.local).toBe(true);
    expect(view.config_env).toBeNull();
    expect(view.gateway_synced).toBe(true);

    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('create() rejects a cloud brand without calling the gateway', async () => {
    await expect(service.create({ id: 'claude-3', brand: 'claude' })).rejects.toThrow(BadRequestException);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('create() rejects a missing/blank required field', async () => {
    await expect(service.create({ id: '', brand: 'ollama' })).rejects.toThrow(BadRequestException);
    expect(await service.list()).toHaveLength(0);
  });

  it('create() rejects a duplicate id without calling the gateway', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });
    fetchMock.mockClear();

    await expect(service.create({ id: 'ollama-1', brand: 'ollama' })).rejects.toThrow(ConflictException);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('update() replaces fields and re-syncs to the gateway', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });

    const view = await service.update('ollama-1', { active: false });

    expect(view.active).toBe(false);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts/ollama-1',
      expect.objectContaining({ method: 'PUT' }),
    );
  });

  it('update() on an unknown id throws NotFoundException', async () => {
    await expect(service.update('does-not-exist', { active: false })).rejects.toThrow(NotFoundException);
  });

  it('remove() deletes the row and tells the gateway', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });

    await service.remove('ollama-1');

    expect(await service.list()).toHaveLength(0);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts/ollama-1',
      expect.objectContaining({ method: 'DELETE' }),
    );
  });

  it('remove() on an unknown id throws NotFoundException', async () => {
    await expect(service.remove('does-not-exist')).rejects.toThrow(NotFoundException);
  });

  // --- Amadeus#27 6a-4: change log ---

  it('create/update/remove each record one accounts event', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });
    await service.update('ollama-1', { model: 'qwen3:8b' });
    await service.remove('ollama-1');

    expect(events.since(0).events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['accounts', 'ollama-1', 'created'],
      ['accounts', 'ollama-1', 'updated'],
      ['accounts', 'ollama-1', 'deleted'],
    ]);
  });

  it('startLogin() posts to the gateway login endpoint and returns the job', async () => {
    const job = {
      session_id: 's1',
      account_id: 'claude-3',
      brand: 'claude',
      config_dir: '/tmp/x',
      status: 'running',
    };
    fetchMock.mockResolvedValue({ ok: true, status: 202, json: async () => job });

    const result = await service.startLogin('claude-3', 'claude');

    expect(result).toEqual(job);
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts/login',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ account_id: 'claude-3', brand: 'claude' }) }),
    );
  });

  it('answers 502 when the gateway is down for startLogin, pollLogin and cancelLogin', async () => {
    fetchMock.mockRejectedValue(
      Object.assign(new TypeError('fetch failed'), { cause: { code: 'ECONNREFUSED' } }),
    );
    for (const call of [
      () => service.startLogin('claude-3', 'claude'),
      () => service.pollLogin('s1'),
      () => service.cancelLogin('s1'),
    ]) {
      const error = await call().catch((e: unknown) => e);
      expect(error).toBeInstanceOf(BadGatewayException);
      expect((error as BadGatewayException).getStatus()).toBe(502);
      expect((error as BadGatewayException).message).toBe('sohbet servisine ulaşılamıyor');
    }
  });

  it('pollLogin() throws NotFoundException on a 404', async () => {
    fetchMock.mockResolvedValue({ ok: false, status: 404, text: async () => 'not found' });
    await expect(service.pollLogin('does-not-exist')).rejects.toThrow(NotFoundException);
  });

  it('cancelLogin() posts to the gateway cancel endpoint', async () => {
    const job = { session_id: 's1', account_id: 'claude-3', brand: 'claude', config_dir: '/tmp/x', status: 'cancelled' };
    fetchMock.mockResolvedValue({ ok: true, status: 200, json: async () => job });

    const result = await service.cancelLogin('s1');

    expect(result.status).toBe('cancelled');
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts/login/s1/cancel',
      expect.objectContaining({ method: 'POST' }),
    );
  });

  it('sendLoginCode() passes the code on and never repeats it in an error', async () => {
    fetchMock.mockResolvedValue({ ok: true, status: 200, json: async () => ({ session_id: 's1', status: 'running' }) });
    await service.sendLoginCode('s1', ' gizli-kod#durum ');
    expect(fetchMock).toHaveBeenCalledWith(
      'http://localhost:8080/v1/accounts/login/s1/code',
      expect.objectContaining({ method: 'POST', body: JSON.stringify({ code: 'gizli-kod#durum' }) }),
    );
    await expect(service.sendLoginCode('s1', '  ')).rejects.toThrow(BadRequestException);
    for (const status of [400, 404, 409]) {
      fetchMock.mockResolvedValue({ ok: false, status, text: async () => 'gizli-kod#durum' });
      const error = (await service.sendLoginCode('s1', 'gizli-kod#durum').catch((e: unknown) => e)) as Error;
      expect(error).toBeInstanceOf(Error);
      expect(error.message).not.toContain('gizli-kod');
    }
  });

  it('finalizeLogin() creates the account once the gateway job is done', async () => {
    const job = {
      session_id: 's1',
      account_id: 'claude-3',
      brand: 'claude',
      config_dir: '/tmp/amadeus/accounts/claude-3',
      status: 'done',
    };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const view = await service.finalizeLogin('s1');

    expect(view.id).toBe('claude-3');
    expect(view.brand).toBe('claude');
    expect(view.config_env).toBe('CLAUDE_CONFIG_DIR');
    expect(view.config_path).toBe('/tmp/amadeus/accounts/claude-3');
    expect(await service.list()).toHaveLength(1);
  });

  it('finalizeLogin() keeps one account for a provider with a single login on the computer', async () => {
    let job = { session_id: 's1', account_id: 'antigravity-1', brand: 'antigravity', config_dir: '/tmp/amadeus/accounts/antigravity-1', status: 'done' };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const first = await service.finalizeLogin('s1');
    expect(first.command).toBe('agy');
    expect(first.config_env).toBe('AMADEUS_ANTIGRAVITY_DIR');

    job = { ...job, session_id: 's2', account_id: 'antigravity-2', config_dir: '/tmp/amadeus/accounts/antigravity-2' };
    const second = await service.finalizeLogin('s2');
    expect(second.id).toBe('antigravity-1');
    expect(second.config_path).toBe('/tmp/amadeus/accounts/antigravity-1');
    expect(await service.list()).toHaveLength(1);
  });

  it('create() refuses a key for a provider that only works with its own login', async () => {
    await expect(service.create({ id: 'antigravity-key', brand: 'antigravity', auth: 'api-key', secret_ref: 'key' })).rejects.toThrow('kendi girişiyle');
    expect(await service.list()).toHaveLength(0);
  });

  it('finalizeLogin() uses the real account email as id when a claude .claude.json is readable', async () => {
    const configDir = mkdtempSync(join(tmpdir(), 'amadeus-claude-'));
    writeFileSync(
      join(configDir, '.claude.json'),
      JSON.stringify({ oauthAccount: { emailAddress: 'ada@example.com' } }),
    );
    const job = { session_id: 's1', account_id: 'pending-claude-1', brand: 'claude', config_dir: configDir, status: 'done' };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const view = await service.finalizeLogin('s1');

    expect(view.id).toBe('ada@example.com');
  });

  it('finalizeLogin() uses the real account email as id when a codex auth.json id_token is readable', async () => {
    const configDir = mkdtempSync(join(tmpdir(), 'amadeus-codex-'));
    const payload = Buffer.from(JSON.stringify({ email: 'ada@example.com' })).toString('base64url');
    const idToken = `eyJhbGciOiJSUzI1NiJ9.${payload}.fake-signature`;
    writeFileSync(join(configDir, 'auth.json'), JSON.stringify({ tokens: { id_token: idToken } }));
    const job = { session_id: 's1', account_id: 'pending-codex-1', brand: 'codex', config_dir: configDir, status: 'done' };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const view = await service.finalizeLogin('s1');

    expect(view.id).toBe('ada@example.com');
  });

  it('finalizeLogin() falls back to the placeholder account_id when the config dir has no readable credentials', async () => {
    const job = { session_id: 's1', account_id: 'pending-claude-1', brand: 'claude', config_dir: '/no/such/dir', status: 'done' };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const view = await service.finalizeLogin('s1');

    expect(view.id).toBe('pending-claude-1');
  });

  it('finalizeLogin() rejects when the job is not done yet', async () => {
    const job = { session_id: 's1', account_id: 'claude-3', brand: 'claude', config_dir: '/tmp/x', status: 'running' };
    fetchMock.mockResolvedValue({ ok: true, status: 200, json: async () => job });

    await expect(service.finalizeLogin('s1')).rejects.toThrow(BadRequestException);
  });

  it('finalizeLogin() is idempotent - a second call returns the existing account', async () => {
    const job = {
      session_id: 's1',
      account_id: 'claude-3',
      brand: 'claude',
      config_dir: '/tmp/amadeus/accounts/claude-3',
      status: 'done',
    };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    const first = await service.finalizeLogin('s1');
    const second = await service.finalizeLogin('s1');

    expect(second.id).toBe(first.id);
    expect(await service.list()).toHaveLength(1);
  });

  it('finalizeLogin() re-login (same email, fresh config dir - e.g. after the CLI refresh token expired) updates config_path instead of keeping the stale one', async () => {
    const configDir1 = mkdtempSync(join(tmpdir(), 'amadeus-claude-'));
    writeFileSync(join(configDir1, '.claude.json'), JSON.stringify({ oauthAccount: { emailAddress: 'ada@example.com' } }));
    let job = { session_id: 's1', account_id: 'pending-claude-1', brand: 'claude', config_dir: configDir1, status: 'done' };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });
    const first = await service.finalizeLogin('s1');
    expect(first.config_path).toBe(configDir1);

    // Session expired, Ada logged in again via the same "+"/Bağla button -
    // a brand new placeholder id and a brand new config dir, same real
    // account/email.
    const configDir2 = mkdtempSync(join(tmpdir(), 'amadeus-claude-'));
    writeFileSync(join(configDir2, '.claude.json'), JSON.stringify({ oauthAccount: { emailAddress: 'ada@example.com' } }));
    job = { session_id: 's2', account_id: 'pending-claude-2', brand: 'claude', config_dir: configDir2, status: 'done' };

    const second = await service.finalizeLogin('s2');

    expect(second.id).toBe('ada@example.com');
    expect(second.config_path).toBe(configDir2);
    expect(await service.list()).toHaveLength(1); // still one account, not a duplicate
  });

  it('finalizeLogin() keeps same-email accounts separate by brand and re-logs into the brand-specific account', async () => {
    const email = 'shared@example.com';
    const writeCodexCredentials = (configDir: string) => {
      const payload = Buffer.from(JSON.stringify({ email })).toString('base64url');
      const idToken = 'eyJhbGciOiJSUzI1NiJ9.' + payload + '.fake-signature';
      writeFileSync(join(configDir, 'auth.json'), JSON.stringify({ tokens: { id_token: idToken } }));
    };

    const claudeConfigDir = mkdtempSync(join(tmpdir(), 'amadeus-claude-'));
    writeFileSync(
      join(claudeConfigDir, '.claude.json'),
      JSON.stringify({ oauthAccount: { emailAddress: email } }),
    );
    let job = {
      session_id: 'claude-login',
      account_id: 'pending-claude-1',
      brand: 'claude',
      config_dir: claudeConfigDir,
      status: 'done',
    };
    fetchMock.mockImplementation(async (url: string) => {
      if (url.includes('/login/')) return { ok: true, status: 200, json: async () => job };
      return { ok: true, status: 200, json: async () => [] };
    });

    await service.finalizeLogin('claude-login');
    const claudeBefore = (await service.list()).find((account) => account.id === email);
    expect(claudeBefore).toMatchObject({ brand: 'claude', config_path: claudeConfigDir });

    const codexConfigDir1 = mkdtempSync(join(tmpdir(), 'amadeus-codex-'));
    writeCodexCredentials(codexConfigDir1);
    job = {
      session_id: 'codex-login',
      account_id: 'pending-codex-1',
      brand: 'codex',
      config_dir: codexConfigDir1,
      status: 'done',
    };
    const codexFirst = await service.finalizeLogin('codex-login');
    const codexId = 'codex:' + email;
    expect(codexFirst.id).toBe(codexId);
    expect(codexFirst.config_path).toBe(codexConfigDir1);
    const afterCodexLogin = await service.list();
    expect(afterCodexLogin).toHaveLength(2);
    expect(afterCodexLogin.find((account) => account.id === email)).toEqual(claudeBefore);

    const codexDoubleSubmit = await service.finalizeLogin('codex-login');
    expect(codexDoubleSubmit.id).toBe(codexId);
    expect(codexDoubleSubmit.config_path).toBe(codexConfigDir1);

    const codexConfigDir2 = mkdtempSync(join(tmpdir(), 'amadeus-codex-'));
    writeCodexCredentials(codexConfigDir2);
    job = {
      session_id: 'codex-relogin',
      account_id: 'pending-codex-2',
      brand: 'codex',
      config_dir: codexConfigDir2,
      status: 'done',
    };
    const codexRelogin = await service.finalizeLogin('codex-relogin');
    expect(codexRelogin.id).toBe(codexId);
    expect(codexRelogin.config_path).toBe(codexConfigDir2);

    const afterCodexRelogin = await service.list();
    expect(afterCodexRelogin).toHaveLength(2);
    expect(afterCodexRelogin.find((account) => account.id === email)).toEqual(claudeBefore);
    expect(afterCodexRelogin.find((account) => account.id === codexId)).toMatchObject({
      brand: 'codex',
      config_path: codexConfigDir2,
    });
  });

  // --- Amadeus#20: credential fields ---

  it('defaults an account with no auth field to subscription-cli', async () => {
    const view = await service.create({ id: 'ollama-1', brand: 'ollama' });

    expect(view.auth).toBe('subscription-cli');
    expect(view.secret_ref).toBeNull();
    expect(view.base_url).toBeNull();
  });

  it('accepts a cloud brand when the credential is a key, not a CLI login', async () => {
    // The CLOUD_BRANDS gate exists so claude/codex cannot exist without a
    // completed CLI login. An api-key account has no login to complete - the
    // secret file IS the credential - so the gate must not apply, or the
    // native engine is unconfigurable for exactly the providers it targets.
    const view = await service.create({
      id: 'claude-api',
      brand: 'claude',
      auth: 'api-key',
      secret_ref: 'anthropic-key.txt',
      base_url: 'https://proxy.internal/v1',
    });

    expect(view.auth).toBe('api-key');
    expect(view.secret_ref).toBe('anthropic-key.txt');
    expect(view.base_url).toBe('https://proxy.internal/v1');
    // No CLI is ever executed for this account, so there is no command.
    expect(view.command).toBe('');
    expect(view.local).toBe(false);
  });

  it('still refuses a cloud brand with a subscription-cli credential', async () => {
    await expect(service.create({ id: 'claude-2', brand: 'claude' })).rejects.toBeInstanceOf(
      BadRequestException,
    );
  });

  it('refuses coming_soon and unknown brands even with an api-key', async () => {
    await expect(
      service.create({ id: 'copilot-1', brand: 'copilot', auth: 'api-key', secret_ref: 'k.txt' }),
    ).rejects.toBeInstanceOf(BadRequestException);
    await expect(
      service.create({ id: 'mystery', brand: 'not-a-provider', auth: 'api-key', secret_ref: 'k.txt' }),
    ).rejects.toBeInstanceOf(BadRequestException);
  });

  it('providers() returns the on-disk catalog without calling the gateway', () => {
    const got = service.providers();
    expect(got.providers.find((p) => p.id === 'claude')?.kind).toBe('cloud_cli');
    expect(got.providers.find((p) => p.id === 'copilot')?.kind).toBe('coming_soon');
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('update() refuses retagging an account onto a coming_soon brand', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });
    await expect(service.update('ollama-1', { brand: 'copilot' })).rejects.toBeInstanceOf(BadRequestException);
  });

  it('refuses a key-based account without a secret_ref', async () => {
    await expect(
      service.create({ id: 'claude-api', brand: 'claude', auth: 'api-key' }),
    ).rejects.toBeInstanceOf(BadRequestException);
  });

  it('refuses a secret_ref that is a path rather than a file name', async () => {
    for (const ref of ['../../etc/passwd', '/etc/passwd', 'sub/key.txt']) {
      await expect(
        service.create({ id: `x-${ref.length}`, brand: 'claude', auth: 'api-key', secret_ref: ref }),
      ).rejects.toBeInstanceOf(BadRequestException);
    }
  });

  it('refuses an unknown auth mode', async () => {
    await expect(
      service.create({ id: 'x', brand: 'ollama', auth: 'magic' }),
    ).rejects.toBeInstanceOf(BadRequestException);
  });

  // This is the regression test for the 2026-09-01 bug class: a PUT that
  // silently dropped fields it was not asked to change. A partial update
  // must never erase a stored credential.
  it('update() preserves credential fields it was not asked to change', async () => {
    await service.create({
      id: 'claude-api',
      brand: 'claude',
      auth: 'api-key',
      secret_ref: 'anthropic-key.txt',
      base_url: 'https://proxy.internal/v1',
    });

    const updated = await service.update('claude-api', { active: false });

    expect(updated.active).toBe(false);
    expect(updated.auth).toBe('api-key');
    expect(updated.secret_ref).toBe('anthropic-key.txt');
    expect(updated.base_url).toBe('https://proxy.internal/v1');
  });

  it('update() sends the credential fields to the gateway, read from the stored row', async () => {
    await service.create({
      id: 'claude-api',
      brand: 'claude',
      auth: 'api-key',
      secret_ref: 'anthropic-key.txt',
    });
    process.env.AMADEUS_GATEWAY_URL = 'http://gateway.test';
    fetchMock.mockClear();

    await service.update('claude-api', { active: false });

    const put = fetchMock.mock.calls.find(([, init]) => init?.method === 'PUT');
    expect(put).toBeDefined();
    const body = JSON.parse(put![1].body as string);
    // Built from the row, not from the caller's patch - otherwise the gateway
    // would receive empty strings and wipe its own copy.
    expect(body.auth).toBe('api-key');
    expect(body.secret_ref).toBe('anthropic-key.txt');
  });

  it('update() can change the credential when asked explicitly', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });

    const updated = await service.update('ollama-1', {
      auth: 'api-key',
      secret_ref: 'ollama-key.txt',
      base_url: 'http://localhost:11434',
    });

    expect(updated.auth).toBe('api-key');
    expect(updated.secret_ref).toBe('ollama-key.txt');
    expect(updated.base_url).toBe('http://localhost:11434');
  });

});
