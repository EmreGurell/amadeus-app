import assert from 'node:assert/strict';
import test from 'node:test';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { createPushRegistrar, type PendingRemoval, type PushRegistrarPorts } from './push-registration.ts';

const CONFIG: MobileConnectionConfig = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_synthetic', sessionId: 'mobile-d1' };
const TOKEN_A = 'ab'.repeat(32);
const TOKEN_B = 'cd'.repeat(32);

function setup(over: Partial<PushRegistrarPorts> & { token?: string | null } = {}) {
  const puts: unknown[] = [];
  const removes: unknown[] = [];
  let stored: string | null = null;
  let pending: PendingRemoval | null = null;
  let clock = 1_000;
  let token: string | null = over.token === undefined ? TOKEN_A : over.token;
  let granted = true;
  let putFails = false;
  const ports: PushRegistrarPorts = {
    permissionGranted: async () => granted,
    deviceToken: async () => token,
    environment: async () => 'sandbox',
    put: async (_config, input) => { if (putFails) throw new Error(`boom ${input.token}`); puts.push(input); },
    remove: async (config) => { removes.push(config.sessionId); },
    sentDigest: { load: async () => stored, save: async (value) => { stored = value; } },
    pendingRemoval: { load: async () => pending, save: async (value) => { pending = value; } },
    now: () => clock,
    ...over,
  };
  return {
    registrar: createPushRegistrar(ports), puts, removes,
    stored: () => stored,
    pending: () => pending,
    advance: (ms: number) => { clock += ms; },
    set: { token: (value: string | null) => { token = value; }, granted: (value: boolean) => { granted = value; }, putFails: (value: boolean) => { putFails = value; } },
  };
}

test('no permission: nothing is asked of the system and nothing is sent', async () => {
  let asked = 0;
  const t = setup({ deviceToken: async () => { asked += 1; return TOKEN_A; } });
  t.set.granted(false);
  assert.equal(await t.registrar.sync(CONFIG), 'no_permission');
  assert.equal(asked, 0);
  assert.deepEqual(t.puts, []);
});

test('permission given: one PUT with the provider, the environment and the token', async () => {
  const t = setup();
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
  assert.deepEqual(t.puts, [{ provider: 'apns', environment: 'sandbox', token: TOKEN_A }]);
});

test('the same token is not sent twice, not even by a new registrar (remembered)', async () => {
  const t = setup();
  await t.registrar.sync(CONFIG);
  assert.equal(await t.registrar.sync(CONFIG), 'unchanged');
  assert.equal(await t.registrar.tokenChanged(CONFIG, TOKEN_A), 'unchanged');
  assert.equal(t.puts.length, 1);
  assert.doesNotMatch(t.stored() ?? '', new RegExp(TOKEN_A));
});

test('a changed token is sent again', async () => {
  const t = setup();
  await t.registrar.sync(CONFIG);
  assert.equal(await t.registrar.tokenChanged(CONFIG, TOKEN_B), 'registered');
  assert.deepEqual(t.puts.map((p) => (p as { token: string }).token), [TOKEN_A, TOKEN_B]);
});

test('a token change without permission is not sent', async () => {
  const t = setup();
  t.set.granted(false);
  assert.equal(await t.registrar.tokenChanged(CONFIG, TOKEN_B), 'no_permission');
  assert.deepEqual(t.puts, []);
});

test('a pairing to another server or device sends again', async () => {
  const t = setup();
  await t.registrar.sync(CONFIG);
  await t.registrar.sync({ ...CONFIG, sessionId: 'mobile-d2' });
  assert.equal(t.puts.length, 2);
});

test('a failed PUT is silent, not remembered, and tried again at the next sync', async () => {
  const t = setup();
  t.set.putFails(true);
  assert.equal(await t.registrar.sync(CONFIG), 'failed');
  assert.equal(t.stored(), null);
  t.set.putFails(false);
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
  assert.equal(t.puts.length, 1);
});

test('no token, a malformed token or no known environment (simulator): nothing is sent', async () => {
  for (const token of [null, '', 'not hex', 'ab'.repeat(2), 'zz'.repeat(32)]) {
    const t = setup({ token });
    assert.equal(await t.registrar.sync(CONFIG), 'unsupported', String(token));
    assert.deepEqual(t.puts, []);
  }
  const t = setup({ environment: async () => null });
  assert.equal(await t.registrar.sync(CONFIG), 'unsupported');
  assert.deepEqual(t.puts, []);
});

test('an uppercase hex token is sent in lower case', async () => {
  const t = setup({ token: TOKEN_A.toUpperCase() });
  await t.registrar.sync(CONFIG);
  assert.equal((t.puts[0] as { token: string }).token, TOKEN_A);
});

test('a system that throws is silent', async () => {
  const t = setup({ deviceToken: async () => { throw new Error('no entitlement'); } });
  assert.equal(await t.registrar.sync(CONFIG), 'failed');
});

test('unregister: one DELETE, and the memory is cleared so a later pairing registers again', async () => {
  const t = setup();
  await t.registrar.sync(CONFIG);
  await t.registrar.unregister(CONFIG);
  assert.deepEqual(t.removes, ['mobile-d1']);
  assert.equal(t.stored(), null);
  await t.registrar.sync(CONFIG);
  assert.equal(t.puts.length, 2);
});

class StatusError extends Error {
  status: number;
  constructor(status: number) { super(`status ${status}`); this.status = status; }
}

test('unregister with the server away: the removal is kept for this server, with no APNs token in it', async () => {
  let offline = true;
  const t = setup({ remove: async () => { if (offline) throw new Error('offline'); } });
  await t.registrar.sync(CONFIG);
  await t.registrar.unregister(CONFIG);
  assert.equal(t.stored(), null);
  assert.equal(t.pending()?.config.baseUrl, CONFIG.baseUrl);
  assert.doesNotMatch(JSON.stringify(t.pending()), new RegExp(TOKEN_A));
  offline = false;
});

test('the kept removal is retried at the next sync and cleared; only then is a new registration made', async () => {
  let offline = true;
  const removes: string[] = [];
  const t = setup({ remove: async (c) => { removes.push(c.deviceToken); if (offline) throw new Error('offline'); } });
  await t.registrar.sync(CONFIG);
  await t.registrar.unregister(CONFIG);
  const other = { ...CONFIG, deviceToken: 'amd_new', sessionId: 'mobile-d2' };
  assert.equal(await t.registrar.sync(other), 'removal_pending');
  assert.equal(t.puts.length, 1, 'nothing new is registered for that server while the removal is pending');
  offline = false;
  assert.equal(await t.registrar.sync(other), 'registered');
  assert.equal(t.pending(), null);
  assert.deepEqual(removes, ['amd_synthetic', 'amd_synthetic', 'amd_synthetic']);
  assert.equal(t.puts.length, 2);
});

test('a removal the server answers with 401 / 403 / 404 is dropped: a revoked device has no token on the server anyway', async () => {
  for (const status of [401, 403, 404]) {
    const t = setup({ remove: async () => { throw new StatusError(status); } });
    await t.registrar.unregister(CONFIG);
    assert.equal(t.pending(), null, String(status));
  }
  const t = setup({ remove: async () => { throw new StatusError(503); } });
  await t.registrar.unregister(CONFIG);
  assert.notEqual(t.pending(), null);
});

test('a retry that is refused with 401 clears the kept removal and unblocks registration', async () => {
  let status = 0;
  const t = setup({ remove: async () => { if (status) throw new StatusError(status); throw new Error('offline'); } });
  await t.registrar.unregister(CONFIG);
  assert.notEqual(t.pending(), null);
  status = 401;
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
  assert.equal(t.pending(), null);
});

test('a kept removal for another server does not block this one', async () => {
  const t = setup({ remove: async () => { throw new Error('offline'); } });
  await t.registrar.unregister({ ...CONFIG, baseUrl: 'https://old.example.com' });
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
  assert.notEqual(t.pending(), null);
});

test('the removal is written before the request, so a request cut short still leaves it', async () => {
  let seen: PendingRemoval | null = null;
  const t = setup({ remove: async () => new Promise(() => {}) });
  void t.registrar.unregister(CONFIG);
  await new Promise((resolve) => setImmediate(resolve));
  seen = t.pending();
  assert.equal(seen?.config.sessionId, CONFIG.sessionId);
});

test('a kept removal older than a week is dropped instead of keeping a credential for good', async () => {
  const t = setup({ remove: async () => { throw new Error('offline'); } });
  await t.registrar.unregister(CONFIG);
  t.advance(8 * 24 * 3600 * 1000);
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
  assert.equal(t.pending(), null);
});

test('a token change queued before leaving the pairing does not register again afterwards', async () => {
  let release: () => void = () => {};
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const t = setup({ permissionGranted: async () => { await gate; return true; } });
  const change = t.registrar.tokenChanged(CONFIG, TOKEN_B);
  const leave = t.registrar.unregister(CONFIG);
  release();
  assert.equal(await change, 'stopped');
  await leave;
  assert.deepEqual(t.puts, []);
  assert.equal(t.stored(), null);
});

test('a sync that starts after leaving works again (a new pairing)', async () => {
  const t = setup();
  await t.registrar.unregister(CONFIG);
  assert.equal(await t.registrar.sync(CONFIG), 'registered');
});

test('overlapping calls do not double-send', async () => {
  const t = setup();
  const results = await Promise.all([t.registrar.sync(CONFIG), t.registrar.sync(CONFIG), t.registrar.tokenChanged(CONFIG, TOKEN_A)]);
  assert.equal(t.puts.length, 1);
  assert.deepEqual(results.sort(), ['registered', 'unchanged', 'unchanged']);
});
