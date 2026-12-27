import assert from 'node:assert/strict';
import test from 'node:test';
import type { AccountSummary, MobileConnectionConfig } from '../domain/entities.ts';
import { createAccountList } from './account-list.ts';

const serverA: MobileConnectionConfig = { baseUrl: 'https://a.test', deviceToken: 'tok-a', sessionId: 's' };
const serverB: MobileConnectionConfig = { baseUrl: 'https://b.test', deviceToken: 'tok-b', sessionId: 's' };
const account = (id: string): AccountSummary => ({ id, brand: 'claude', active: true, auth: 'subscription-cli', local: false, endpointHost: null, endpointCustom: false });

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (error: unknown) => void;
  const promise = new Promise<T>((res, rej) => { resolve = res; reject = rej; });
  return { promise, resolve, reject };
}

test('loading, then the list; an empty list is ready and empty', async () => {
  const answers = [[account('a1')], []];
  const list = createAccountList({ list: async () => answers.shift()! });
  assert.deepEqual(list.state(serverA), { status: 'loading' });
  await list.load(serverA);
  assert.deepEqual(list.state(serverA), { status: 'ready', accounts: [account('a1')], refreshing: false });
  await list.load(serverA);
  assert.deepEqual(list.state(serverA), { status: 'ready', accounts: [], refreshing: false });
});

test('a failed read is an error state, and a retry can recover', async () => {
  let fail = true;
  const list = createAccountList({ list: async () => { if (fail) throw new Error('500'); return [account('a1')]; } });
  await list.load(serverA);
  assert.deepEqual(list.state(serverA), { status: 'error' });
  fail = false;
  await list.load(serverA);
  assert.equal(list.state(serverA).status, 'ready');
});

test('a refresh of the same server keeps its list on screen until the answer is in', async () => {
  const next = deferred<AccountSummary[]>();
  let calls = 0;
  const list = createAccountList({ list: async () => (++calls === 1 ? [account('a1')] : next.promise) });
  await list.load(serverA);
  const refreshing = list.load(serverA);
  assert.deepEqual(list.state(serverA), { status: 'ready', accounts: [account('a1')], refreshing: true });
  next.resolve([account('a2')]);
  await refreshing;
  assert.deepEqual(list.state(serverA), { status: 'ready', accounts: [account('a2')], refreshing: false });
});

test('another server never sees the previous server\'s list, and a late answer from it is dropped', async () => {
  const slowA = deferred<AccountSummary[]>();
  const answers = new Map<string, () => Promise<AccountSummary[]>>([
    ['https://a.test', async () => [account('a1')]],
    ['https://b.test', async () => [account('b1')]],
  ]);
  const list = createAccountList({ list: (config) => answers.get(config.baseUrl)!() });
  await list.load(serverA);
  assert.equal(list.state(serverA).status, 'ready');
  assert.deepEqual(list.state(serverB), { status: 'loading' }, 'B before its read: loading, not A\'s accounts');
  // Same address, another device token (re-paired): another server as far as the list goes.
  assert.deepEqual(list.state({ ...serverA, deviceToken: 'tok-new' }), { status: 'loading' });

  answers.set('https://a.test', () => slowA.promise);
  const lateA = list.load(serverA);
  await list.load(serverB);
  slowA.resolve([account('a-late')]);
  await lateA;
  assert.deepEqual(list.state(serverB), { status: 'ready', accounts: [account('b1')], refreshing: false });
  assert.deepEqual(list.state(serverA), { status: 'loading' }, 'A\'s late answer is not shown for A either once B is on');
});

test('notifies subscribers on every change and stops after unsubscribe', async () => {
  const list = createAccountList({ list: async () => [account('a1')] });
  let seen = 0;
  const stop = list.subscribe(() => { seen += 1; });
  await list.load(serverA);
  assert.equal(seen, 2);
  stop();
  await list.load(serverA);
  assert.equal(seen, 2);
});
