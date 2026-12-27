import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { isApiProvider, lookupProvider, PROVIDERS, requiresLogin } from '../providers/catalog';
import { AccountsService, gatewayKeyRef, phoneAccountView } from './accounts.service';

const repo = join(__dirname, '../../../../..');
const KEY = 'sk-gizli-anahtar';
const REF = gatewayKeyRef('or-1');

describe('provider catalog: OpenAI compatible brands', () => {
  it('lists each preset as an api brand, none of them behind a CLI login', () => {
    const rows = PROVIDERS.filter((p) => p.kind === 'api');
    expect(rows.map((p) => [p.id, p.label])).toEqual([
      ['openrouter', 'OpenRouter'],
      ['deepseek', 'DeepSeek'],
      ['moonshot', 'Kimi (Moonshot)'],
      ['lmstudio', 'LM Studio'],
      ['openai-compat', 'Özel (OpenAI uyumlu)'],
    ]);
    for (const row of rows) {
      expect(requiresLogin(row.id)).toBe(false);
      expect(isApiProvider(row.id)).toBe(true);
      expect(row.login_args).toBeUndefined();
      expect(row.command).toBeUndefined();
    }
    expect(lookupProvider('lmstudio')?.key_required).toBeUndefined();
    expect(lookupProvider('openai-compat')?.base_url).toBeUndefined();
  });

  // The gateway's TestSecretRefForKnownVectors reads the same file.
  it('derives the ref of a kept key as the gateway does', () => {
    const vectors = JSON.parse(readFileSync(join(repo, 'internal/accounts/testdata/gateway_key_refs.json'), 'utf8')) as { id: string; ref: string }[];
    expect(vectors.length).toBeGreaterThan(0);
    for (const { id, ref } of vectors) expect(gatewayKeyRef(id)).toBe(ref);
  });

  // The gateway's Go test holds that file to the preset table.
  it('is the gateway catalog, byte for byte', () => {
    expect(readFileSync(join(__dirname, '../providers/catalog.data.json'), 'utf8')).toBe(
      readFileSync(join(repo, 'internal/providers/catalog.json'), 'utf8'),
    );
  });
});

describe('AccountsService: OpenAI compatible brands', () => {
  let db: DrizzleDb;
  let events: EventsService;
  let service: AccountsService;
  let calls: { method: string; url: string; body: Record<string, unknown> }[];
  let answer: (call: { method: string; url: string; body: Record<string, unknown> }) => { status: number; body: unknown };

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    service = new AccountsService(db, events);
    calls = [];
    // What the gateway does with a write: names the key, cleans the URL, and
    // leaves out what is empty (Go: TestAccountWriteAnswerHasWhatTheBackendChecks).
    answer = ({ method, url, body }) => {
      const id = method === 'POST' ? String(body.id) : decodeURIComponent(url.split('/').pop()!);
      return {
        status: method === 'POST' ? 201 : 200,
        body: {
          id,
          brand: body.brand,
          command: body.command,
          active: body.active,
          model: body.model || undefined,
          local: body.local || undefined,
          auth: body.auth,
          secret_ref: body.api_key ? gatewayKeyRef(id) : body.secret_ref || undefined,
          base_url: String(body.base_url ?? '').trim().replace(/\/+$/, '').replace(/\/chat\/completions$/, '') || undefined,
        },
      };
    };
    global.fetch = (async (url: string, init: RequestInit = {}) => {
      const method = init.method ?? 'GET';
      if (method === 'GET') return { ok: true, status: 200, json: async () => [] };
      const call = { method, url, body: init.body ? JSON.parse(init.body as string) : {} };
      calls.push(call);
      const { status, body } = answer(call);
      return { ok: status < 400, status, json: async () => body };
    }) as unknown as typeof fetch;
  });

  it('hands the key to the gateway and keeps only the name it answers with', async () => {
    const view = await service.create({ id: 'or-1', brand: 'openrouter', model: 'vendor/m', api_key: ` ${KEY} ` });

    expect(calls).toHaveLength(1);
    expect(calls[0]).toMatchObject({
      method: 'POST',
      body: { id: 'or-1', brand: 'openrouter', auth: 'api-key', local: false, command: '', api_key: KEY },
    });
    expect(view).toMatchObject({
      id: 'or-1', auth: 'api-key', secret_ref: REF, base_url: null, model: 'vendor/m', local: false, gateway_synced: true,
    });
    const seen = JSON.stringify([view, await service.list(), await service.get('or-1'), events.since(0)]);
    expect(seen).not.toContain(KEY);
    const stored = JSON.stringify((db as unknown as { $client: { prepare(sql: string): { all(): unknown[] } } }).$client.prepare('select * from accounts').all());
    expect(stored).toContain(REF);
    expect(stored).not.toContain(KEY);
  });

  it('adds keyless local accounts, with the URL as the gateway stores it', async () => {
    const lm = await service.create({ id: 'lm-1', brand: 'lmstudio' });
    expect(lm).toMatchObject({ auth: 'subscription-cli', local: true, command: '', secret_ref: null, base_url: null });
    const own = await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: 'http://127.0.0.1:11434/v1/', api_key: '  ' });
    expect(own).toMatchObject({ auth: 'subscription-cli', local: true, base_url: 'http://127.0.0.1:11434/v1' });
    expect(calls.every((call) => !('api_key' in call.body))).toBe(true);
  });

  it('keeps LM Studio local with a key; a custom endpoint with one is not', async () => {
    expect(await service.create({ id: 'lm-1', brand: 'lmstudio', api_key: KEY })).toMatchObject({ auth: 'api-key', local: true });
    expect(await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: 'https://x/v1', api_key: KEY })).toMatchObject({ auth: 'api-key', local: false });
  });

  it.each([
    [400, 'or-1: openrouter hesabı yalnız API anahtarıyla çalışır', 400],
    [400, 'oc-1: openai-compat hesabı için base_url zorunlu', 400],
    [409, 'accounts: id already exists', 409],
    [500, 'API anahtarı kaydedilemedi', 502],
  ])('stores nothing the gateway refused (%i %s)', async (status, error, want) => {
    answer = () => ({ status, body: { error } });
    const refused = await service.create({ id: 'or-1', brand: 'openrouter' }).catch((e: unknown) => e);
    expect(refused).toMatchObject({ status: want, message: error });
    expect(await service.list()).toEqual([]);
    expect(events.since(0).events).toEqual([]);
  });

  it('stores nothing while the gateway is away', async () => {
    global.fetch = (async () => { throw new TypeError('fetch failed'); }) as unknown as typeof fetch;
    const refused = await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY }).catch((e: Error) => e);
    expect(refused).toMatchObject({ status: 502, message: 'sohbet servisine ulaşılamıyor' });
    expect(await service.list()).toEqual([]);
  });

  it('offers no CLI login and takes no file name', async () => {
    for (const input of [
      { auth: 'subscription-cli' }, { auth: 'oauth-token', api_key: KEY }, { secret_ref: 'skill-x-token.txt' },
    ]) {
      await expect(service.create({ id: 'or-1', brand: 'openrouter', ...input })).rejects.toMatchObject({ status: 400 });
    }
    await expect(service.startLogin('or-1', 'openrouter')).rejects.toMatchObject({ status: 400 });
    expect(calls).toEqual([]);
  });

  it('refuses a taken id before the gateway hears of it', async () => {
    await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
    calls = [];
    await expect(service.create({ id: 'or-1', brand: 'openrouter', api_key: 'sk-2' })).rejects.toMatchObject({ status: 409 });
    expect(calls).toEqual([]);
  });

  it('edits without the key, replaces the key, and turns a keyless account into a keyed one', async () => {
    await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
    const edited = await service.update('or-1', { model: 'vendor/n', active: false });
    expect(calls[1]).toMatchObject({ method: 'PUT', body: { auth: 'api-key', secret_ref: REF, model: 'vendor/n', active: false } });
    expect(calls[1].body).not.toHaveProperty('api_key');
    expect(edited).toMatchObject({ auth: 'api-key', secret_ref: REF, model: 'vendor/n', active: false });

    await service.update('or-1', { api_key: 'sk-yeni' });
    expect(calls[2].body.api_key).toBe('sk-yeni');
    expect(JSON.stringify(await service.list())).not.toContain('sk-yeni');

    await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: 'http://127.0.0.1:1/v1' });
    expect(await service.update('oc-1', { api_key: KEY })).toMatchObject({ auth: 'api-key', local: false, secret_ref: gatewayKeyRef('oc-1') });
  });

  it('keeps the row as it was when the gateway refuses the edit', async () => {
    const before = await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: 'http://127.0.0.1:1/v1' });
    answer = () => ({ status: 400, body: { error: 'base_url değeri geçersiz' } });
    await expect(service.update('oc-1', { base_url: 'ftp://x' })).rejects.toMatchObject({ status: 400, message: 'base_url değeri geçersiz' });
    expect(await service.get('oc-1')).toEqual(before);
    answer = () => ({ status: 404, body: { error: 'accounts: id not found' } });
    await expect(service.update('oc-1', { model: 'm' })).rejects.toMatchObject({ status: 409 });
  });

  it('never changes a brand, to or from one of these', async () => {
    await service.create({ id: 'ollama-1', brand: 'ollama' });
    await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
    calls = [];
    await expect(service.update('ollama-1', { brand: 'openrouter' })).rejects.toMatchObject({ status: 400 });
    await expect(service.update('or-1', { brand: 'ollama' })).rejects.toMatchObject({ status: 400 });
    await expect(service.update('or-1', { secret_ref: 'skill-x-token.txt' })).rejects.toMatchObject({ status: 400 });
    await expect(service.update('or-1', { auth: 'subscription-cli' })).rejects.toMatchObject({ status: 400 });
    expect(calls).toEqual([]);
  });

  it('removes an account only once the gateway has dropped it and its key', async () => {
    await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
    answer = () => ({ status: 500, body: {} });
    await expect(service.remove('or-1')).rejects.toMatchObject({ status: 502 });
    expect(await service.list()).toHaveLength(1);
    answer = () => ({ status: 404, body: {} });
    await service.remove('or-1');
    expect(await service.list()).toEqual([]);
    expect(events.since(0).events.map((e) => e.kind)).toEqual(['created', 'deleted']);
  });

  describe('when the row cannot be stored', () => {
    const failWrites = (op: 'INSERT' | 'UPDATE') =>
      (db as unknown as { $client: { exec(sql: string): void } }).$client.exec(
        `CREATE TRIGGER fail_write BEFORE ${op} ON accounts BEGIN SELECT RAISE(ABORT, 'disk dolu'); END`,
      );

    it.each([[true, 'Hesap kaydedilemedi, değişiklik geri alındı'], [false, 'geri alınamadı']])(
      'takes a new account back from the gateway (done: %s)',
      async (done, message) => {
        failWrites('INSERT');
        const plain = answer;
        answer = (call) => (call.body.revert ? { status: done ? 204 : 500, body: {} } : plain(call));
        const refused = await service
          .create({ id: 'oc/1', brand: 'openai-compat', base_url: 'https://llm.example/v1', api_key: KEY })
          .catch((e: Error) => e);
        expect(refused).toMatchObject({ status: 500, message: expect.stringContaining(message) as string });
        expect(JSON.stringify(refused)).not.toMatch(/llm\.example|sk-gizli|disk dolu/);
        expect(calls.map((c) => c.method)).toEqual(['POST', 'PUT']);
        expect(calls[0].body.change_id).toEqual(expect.stringMatching(/^[0-9a-f-]{36}$/));
        // The name of the write and nothing else: no key travels back.
        expect(calls[1].url).toMatch(/\/v1\/accounts\/oc%2F1$/);
        expect(calls[1].body).toEqual({ revert: calls[0].body.change_id });
        expect(await service.list()).toEqual([]);
        expect(events.since(0).events).toEqual([]);
      },
    );

    it('takes an edit back and keeps the row as it was', async () => {
      const before = await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      failWrites('UPDATE');
      const first = calls[0].body.change_id;
      const refused = service.update('or-1', { base_url: 'https://llm.example/v1', api_key: 'sk-gizli-iki' });
      await expect(refused).rejects.toMatchObject({ status: 500, message: 'Hesap kaydedilemedi, değişiklik geri alındı' });
      expect(calls[2].body).toEqual({ revert: calls[1].body.change_id });
      expect(calls[1].body.change_id).not.toBe(first);
      expect(await service.get('or-1')).toEqual(before);
      expect(events.since(0).events.map((e) => e.kind)).toEqual(['created']);
    });

    it('says so when the gateway is away by then', async () => {
      await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      failWrites('UPDATE');
      const reach = global.fetch;
      global.fetch = (async (url: string, init: RequestInit = {}) => {
        if (String(init.body).includes('"revert"')) throw new TypeError('fetch failed');
        return reach(url, init);
      }) as unknown as typeof fetch;
      await expect(service.update('or-1', { api_key: 'sk-2' })).rejects.toMatchObject({
        status: 500, message: expect.stringContaining('geri alınamadı') as string,
      });
    });

    it('takes an edit back whose row is gone', async () => {
      await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      const plain = answer;
      answer = (call) => {
        if (call.body.change_id) (db as unknown as { $client: { exec(sql: string): void } }).$client.exec('DELETE FROM accounts');
        return plain(call);
      };
      await expect(service.update('or-1', { api_key: 'sk-2' })).rejects.toMatchObject({ status: 500 });
      expect(calls[2].body).toEqual({ revert: calls[1].body.change_id });
    });
  });

  describe('when the answer of the gateway gets lost', () => {
    const loseAnswers = (how: 'connection' | 'body') => {
      const reach = global.fetch;
      global.fetch = (async (url: string, init: RequestInit = {}) => {
        const res = await reach(url, init);
        if (!String(init.body).includes('change_id')) return res;
        if (how === 'connection') throw new TypeError('terminated');
        return { ok: true, status: 200, json: async () => { throw new SyntaxError('Unexpected end of JSON input'); } };
      }) as unknown as typeof fetch;
    };

    it.each(['connection', 'body'] as const)('takes the write back and stores nothing (%s)', async (how) => {
      const before = await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      calls = [];
      loseAnswers(how);
      await expect(service.create({ id: 'or-2', brand: 'openrouter', api_key: 'sk-2' })).rejects.toMatchObject({ status: 502 });
      await expect(service.update('or-1', { base_url: 'https://llm.example/v1', api_key: 'sk-3' })).rejects.toMatchObject({ status: 502 });
      expect(calls.map((c) => c.method)).toEqual(['POST', 'PUT', 'PUT', 'PUT']);
      expect(calls[1].url).toMatch(/\/v1\/accounts\/or-2$/);
      expect(calls[1].body).toEqual({ revert: calls[0].body.change_id });
      expect(calls[3].body).toEqual({ revert: calls[2].body.change_id });
      expect(await service.list()).toEqual([before]);
    });
  });

  describe('when the gateway answers 2xx with something else', () => {
    type Answer = Record<string, unknown>;
    const OWN = 'https://llm.example/v1';
    const without = (field: string) => (good: Answer) => Object.fromEntries(Object.entries(good).filter(([name]) => name !== field));
    const having = (patch: Answer) => (good: Answer) => ({ ...good, ...patch });
    const broken: [string, (good: Answer) => unknown][] = [
      ['{}', () => ({})],
      ['null', () => null],
      ['a list', () => []],
      ['a text', () => 'ok'],
      ['a number', () => 1],
      ...['id', 'brand', 'command', 'active', 'auth', 'secret_ref', 'base_url'].map(
        (field): [string, (good: Answer) => unknown] => [`no ${field}`, without(field)],
      ),
      ['another id', having({ id: 'baska' })],
      ['a number as id', having({ id: 1 })],
      ['another brand', having({ brand: 'deepseek' })],
      ['another auth', having({ auth: 'subscription-cli' })],
      ['a text as active', having({ active: 'true' })],
      ['a text as local', having({ local: 'false' })],
      ['null as local', having({ local: null })],
      ['an account that is local', having({ local: true })],
      ['an empty secret_ref', having({ secret_ref: '' })],
      ['null as secret_ref', having({ secret_ref: null })],
      ['a number as secret_ref', having({ secret_ref: 5 })],
      ['a list as secret_ref', having({ secret_ref: [REF] })],
      ['a path as secret_ref', having({ secret_ref: '../../etc/passwd' })],
      ['a file as secret_ref', having({ secret_ref: 'skill-x-token.txt' })],
      ['a cut secret_ref', having({ secret_ref: REF.slice(0, -1) })],
      ['a secret_ref with more to it', having({ secret_ref: `${REF}\n` })],
      ['null as base_url', having({ base_url: null })],
      ['an object as base_url', having({ base_url: {} })],
      ['a list as base_url', having({ base_url: [OWN] })],
      ['a base_url without a scheme', having({ base_url: 'llm.example/v1' })],
      ['a base_url of another scheme', having({ base_url: 'ftp://llm.example/v1' })],
      ['a base_url without a host', having({ base_url: 'https:///v1' })],
      ['a base_url with credentials', having({ base_url: 'https://u:p@llm.example/v1' })],
      ['a base_url with a query', having({ base_url: `${OWN}?k=v` })],
      ['a base_url with a line break', having({ base_url: `${OWN}\nx` })],
    ];
    // Breaks the answers to writes; a revert is done as ever.
    const breakAnswers = (how: (good: Answer) => unknown) => {
      const plain = answer;
      answer = (call) => {
        if (call.body.revert) return { status: 204, body: null };
        const good = plain(call);
        return { status: good.status, body: how(JSON.parse(JSON.stringify(good.body)) as Answer) };
      };
    };
    const refusal = { status: 502, message: 'sohbet servisinin yanıtı eksik ya da geçersiz, hesap kaydedilmedi' };
    const rows = () =>
      (db as unknown as { $client: { prepare(sql: string): { all(): unknown[] } } }).$client.prepare('select * from accounts').all();
    const tookBack = () => {
      expect(calls).toHaveLength(2);
      expect(calls[1]).toMatchObject({ method: 'PUT', body: { revert: calls[0].body.change_id } });
      expect(Object.keys(calls[1].body)).toEqual(['revert']);
      expect(calls[0].body.change_id).toEqual(expect.stringMatching(/^[0-9a-f-]{36}$/));
    };

    it.each(broken)('adds nothing: %s', async (_, how) => {
      breakAnswers(how);
      await expect(service.create({ id: 'oc-1', brand: 'openai-compat', base_url: OWN, api_key: KEY })).rejects.toMatchObject(refusal);
      tookBack();
      expect(calls[1].url).toMatch(/\/v1\/accounts\/oc-1$/);
      expect(rows()).toEqual([]);
      expect(events.since(0).events).toEqual([]);
    });

    it.each(broken)('changes nothing: %s', async (_, how) => {
      await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: OWN, api_key: KEY });
      const before = rows();
      breakAnswers(how);
      for (const edit of [{ base_url: 'https://iki.example/v1', api_key: 'sk-2' }, { model: 'm' }]) {
        calls = [];
        await expect(service.update('oc-1', edit)).rejects.toMatchObject(refusal);
        tookBack();
        expect(rows()).toEqual(before);
      }
      expect(events.since(0).events.map((e) => e.kind)).toEqual(['created']);
    });

    // Well formed, but the key of another account: the gateway would never
    // load it for this one.
    it("takes no ref but the account's own for a new key", async () => {
      const other = having({ secret_ref: gatewayKeyRef('baska') });
      const plainAnswer = answer;
      breakAnswers(other);
      await expect(service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY })).rejects.toMatchObject(refusal);
      tookBack();
      expect(rows()).toEqual([]);

      answer = plainAnswer;
      const before = await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      breakAnswers(other);
      calls = [];
      await expect(service.update('or-1', { api_key: 'sk-2' })).rejects.toMatchObject(refusal);
      tookBack();
      expect(await service.get('or-1')).toEqual(before);
    });

    it('keeps the ref of an account whose key was not replaced', async () => {
      await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
      breakAnswers(having({ secret_ref: REF.replace('0', 'f') }));
      await expect(service.update('or-1', { model: 'm' })).rejects.toMatchObject(refusal);
      expect(await service.get('or-1')).toMatchObject({ secret_ref: REF, model: null });
    });

    it.each<[string, (good: Answer) => unknown]>([
      ['{}', () => ({})],
      ['a ref it has no key for', having({ secret_ref: REF })],
      ['a number as secret_ref', having({ secret_ref: 0 })],
      ['not local', without('local')],
      ['another auth', having({ auth: 'api-key' })],
      ['a number as base_url', having({ base_url: 0 })],
    ])('holds a keyless account to the rest: %s', async (_, how) => {
      const before = await service.create({ id: 'lm-1', brand: 'lmstudio' });
      breakAnswers(how);
      calls = [];
      await expect(service.create({ id: 'lm-2', brand: 'lmstudio' })).rejects.toMatchObject(refusal);
      tookBack();
      calls = [];
      await expect(service.update('lm-1', { model: 'm' })).rejects.toMatchObject(refusal);
      tookBack();
      expect(await service.list()).toEqual([before]);
    });

    it('holds a keyed account to a ref when no key was sent either', async () => {
      await expect(service.create({ id: 'or-1', brand: 'openrouter', auth: 'api-key' })).rejects.toMatchObject(refusal);
      expect(calls.map((call) => Object.keys(call.body).includes('revert'))).toEqual([false, true]);
      expect(rows()).toEqual([]);
    });

    it('does not take a missing base_url for the default when there was one', async () => {
      breakAnswers(without('base_url'));
      await expect(service.create({ id: 'or-1', brand: 'openrouter', base_url: ' HTTPS://llm.example/v1', api_key: KEY })).rejects.toMatchObject(refusal);
      await expect(service.create({ id: 'oc-1', brand: 'openai-compat' })).rejects.toMatchObject(refusal);
      expect(rows()).toEqual([]);
    });

    // As the gateway writes them, empty fields there or left out.
    it.each([true, false])('takes the valid ones (empty fields left out: %s)', async (leftOut) => {
      if (!leftOut) breakAnswers((good) => ({ secret_ref: '', base_url: '', local: false, ...good }));
      expect(await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY })).toMatchObject({ secret_ref: REF, base_url: null, local: false });
      expect(await service.update('or-1', { model: 'm' })).toMatchObject({ secret_ref: REF, model: 'm' });
      expect(await service.update('or-1', { base_url: `${OWN}/chat/completions`, api_key: 'sk-2' })).toMatchObject({ secret_ref: REF, base_url: OWN });
      expect(await service.update('or-1', { base_url: '', api_key: 'sk-3', active: false })).toMatchObject({ base_url: null, active: false });
      // Nothing but the end of a chat address: the default, says the gateway.
      expect(await service.create({ id: 'or-2', brand: 'openrouter', base_url: ' /chat/completions', api_key: KEY })).toMatchObject({ base_url: null });
      expect(await service.create({ id: 'lm-1', brand: 'lmstudio' })).toMatchObject({ secret_ref: null, base_url: null, local: true });
      expect(await service.update('lm-1', { model: 'm' })).toMatchObject({ secret_ref: null, model: 'm' });
      expect(await service.update('lm-1', { api_key: KEY })).toMatchObject({ auth: 'api-key', secret_ref: gatewayKeyRef('lm-1'), local: true });
      for (const [i, url] of ['http://127.0.0.1:11434/v1', 'http://[::1]:1/v1', 'http://localhost', 'https://llm.example/a b#c', 'http://:1234/v1'].entries()) {
        expect(await service.create({ id: `oc-${i}`, brand: 'openai-compat', base_url: url })).toMatchObject({ secret_ref: null, base_url: url, local: true });
      }
      expect(calls.filter((call) => call.body.revert)).toEqual([]);
    });
  });

  // The phone does not offer these brands as a picker tab. What it reads
  // (accounts in the narrower phone view, and an agent on one of them) must
  // pass through its own parsers as any other row, and its picker must not
  // list them as a source.
  it('answers the mobile client can read', async () => {
    await service.create({ id: 'or-1', brand: 'openrouter', api_key: KEY });
    await service.create({ id: 'oc-1', brand: 'openai-compat', base_url: 'http://127.0.0.1:1/v1' });
    const accounts = JSON.parse(JSON.stringify((await service.list()).map(phoneAccountView)));
    const agents = [{ id: 'hera', name: 'Hera', brand: 'openai-compat', task: 't', engine: 'native', disabled: false }];
    const mobile = join(repo, 'apps/mobile/src');
    const script = `
      const { createHttpModelCatalogRepository } = await import(${JSON.stringify(join(mobile, 'data/http-model-catalog-repository.ts'))});
      const { createHttpAgentsRepository } = await import(${JSON.stringify(join(mobile, 'data/http-agents-repository.ts'))});
      const { createHttpAccountsRepository } = await import(${JSON.stringify(join(mobile, 'data/http-accounts-repository.ts'))});
      const { firstActiveAccount, SELECTABLE_BRANDS, targetLabel, effortsFor } = await import(${JSON.stringify(join(mobile, 'application/chat-target.ts'))});
      const { providerBrand, chatBrandLabel } = await import(${JSON.stringify(join(mobile, 'application/provider-brand.ts'))});
      const fetcher = async (url) => new Response(JSON.stringify(String(url).includes('/agents') ? ${JSON.stringify(agents)} : ${JSON.stringify(accounts)}), { status: 200, headers: { 'content-type': 'application/json' } });
      const config = { baseUrl: 'http://x', token: 't', backendUrl: 'http://x', deviceToken: 't' };
      const accounts = await createHttpModelCatalogRepository(fetcher).accounts(config);
      const agents = await createHttpAgentsRepository(fetcher).list(config);
      const screen = await createHttpAccountsRepository(fetcher).list(config);
      console.log(JSON.stringify({
        accounts,
        screen,
        agent: agents[0],
        label: targetLabel({ kind: 'agent', agent: agents[0] }, null),
        usable: SELECTABLE_BRANDS.filter((brand) => firstActiveAccount(accounts, brand)),
        efforts: effortsFor({ kind: 'brand', brand: 'openrouter' }, null),
        logos: ['openrouter', 'deepseek', 'openai-compat'].map((brand) => [providerBrand(brand)?.label ?? null, chatBrandLabel(brand)]),
      }));
    `;
    const out = JSON.parse(execFileSync(process.execPath, ['--experimental-strip-types', '--input-type=module', '-e', script], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }));
    expect(out).toMatchObject({
      accounts: [{ id: 'or-1', brand: 'openrouter', active: true }, { id: 'oc-1', brand: 'openai-compat', active: true }],
      // The read-only account screen: the catalog's public host for a brand
      // URL; an own URL is only marked custom, its host never sent.
      screen: [
        { id: 'or-1', brand: 'openrouter', active: true, auth: 'api-key', local: false, endpointHost: 'openrouter.ai', endpointCustom: false },
        { id: 'oc-1', brand: 'openai-compat', active: true, local: true, endpointHost: null, endpointCustom: true },
      ],
      agent: { id: 'hera', name: 'Hera', brand: 'openai-compat', engine: 'native' },
      label: 'Hera',
      usable: [],
      efforts: [],
      // Names as on the desktop (H3.1d-2).
      logos: [['OpenRouter', 'OpenRouter'], ['DeepSeek', 'DeepSeek'], ['Özel (OpenAI uyumlu)', 'Özel (OpenAI uyumlu)']],
    });
  });
});
