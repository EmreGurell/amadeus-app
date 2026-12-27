import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';

// H7.3b-2: the real wiring (push.ts, notifications.ts) against a fake system: a fake Notifications module, a fake secure
// store and a fake server. The rules themselves are tested in application/push-registration.test.ts.

const TOKEN_A = 'ab'.repeat(32);
const TOKEN_B = 'cd'.repeat(32);
const CONFIG = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_synthetic', sessionId: 'mobile-d1' };

const MISSING = Symbol('missing module');

function load(file: string, mocks: Record<string, unknown>): Record<string, any> {
  const code = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  const exports: Record<string, any> = {};
  const blank = () => new Proxy({}, { get: (_target, name) => (name === '__esModule' ? true : () => undefined) });
  runInNewContext(code, { exports, setTimeout, require: (id: string) => {
    if (mocks[id] === MISSING) throw new Error(`Cannot find module '${id}'`);
    return mocks[id] ?? blank();
  } });
  return exports;
}

function system(over: { granted?: boolean; os?: string; environment?: string | null; noApplication?: boolean; failDelete?: boolean } = {}) {
  const fail = { delete: over.failDelete ?? false };
  const calls: string[] = [];
  const puts: any[] = [];
  const listeners: Array<(token: { type: string; data: string }) => void> = [];
  const stored = new Map<string, string>();
  const state = { granted: over.granted ?? true, token: TOKEN_A };
  const registration = load('../application/push-registration.ts', {});
  const push = load('./push.ts', {
    'expo-application': over.noApplication ? MISSING : { getIosPushNotificationServiceEnvironmentAsync: async () => over.environment === undefined ? 'development' : over.environment },
    'expo-notifications': {
      getPermissionsAsync: async () => ({ granted: state.granted }),
      getDevicePushTokenAsync: async () => ({ type: 'ios', data: state.token }),
      addPushTokenListener: (listener: (token: { type: string; data: string }) => void) => { listeners.push(listener); return { remove: () => { listeners.splice(listeners.indexOf(listener), 1); } }; },
    },
    'expo-secure-store': {
      getItemAsync: async (key: string) => stored.get(key) ?? null,
      setItemAsync: async (key: string, value: string) => { stored.set(key, value); },
      deleteItemAsync: async (key: string) => { stored.delete(key); },
    },
    'react-native': { Platform: { OS: over.os ?? 'ios' } },
    '../application/push-registration.ts': registration,
    '../data/http-push-token-repository.ts': {
      createHttpPushTokenRepository: () => ({
        put: async (_config: unknown, input: unknown) => { calls.push('PUT'); puts.push(input); },
        remove: async () => { calls.push('DELETE'); if (fail.delete) throw new Error('offline'); },
      }),
    },
  });
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  return { push, fail, calls, puts, listeners, state, stored, settle };
}

test('permission missing: no token is registered; once it is given, one PUT', async () => {
  const t = system({ granted: false });
  const stop = t.push.startPushRegistration(CONFIG);
  await t.settle();
  assert.deepEqual(t.calls, []);
  t.state.granted = true;
  t.push.pushPermissionGranted();
  await t.settle();
  assert.deepEqual(JSON.parse(JSON.stringify(t.puts)), [{ provider: 'apns', environment: 'sandbox', token: TOKEN_A }]);
  stop();
});

test('a production-signed build registers for production; an unknown environment (simulator) registers nothing', async () => {
  const production = system({ environment: 'production' });
  production.push.startPushRegistration(CONFIG);
  await production.settle();
  assert.equal(production.puts[0].environment, 'production');
  const simulator = system({ environment: null });
  simulator.push.startPushRegistration(CONFIG);
  await simulator.settle();
  assert.deepEqual(simulator.calls, []);
});

test('the same token on the next open is not sent again; a changed token is', async () => {
  const t = system();
  const stop = t.push.startPushRegistration(CONFIG);
  await t.settle();
  stop();
  t.push.startPushRegistration(CONFIG);
  await t.settle();
  assert.equal(t.calls.length, 1);
  t.listeners[0]!({ type: 'ios', data: TOKEN_B });
  await t.settle();
  assert.deepEqual(t.puts.map((p) => p.token), [TOKEN_A, TOKEN_B]);
});

test('leaving the pairing sends one DELETE and forgets what was sent', async () => {
  const t = system();
  t.push.startPushRegistration(CONFIG);
  await t.settle();
  await t.push.unregisterPush(CONFIG);
  assert.deepEqual(t.calls, ['PUT', 'DELETE']);
  assert.equal(t.stored.size, 0);
});

test('stopping removes the token listener; Android does nothing at all', async () => {
  const t = system();
  const stop = t.push.startPushRegistration(CONFIG);
  assert.equal(t.listeners.length, 1);
  stop();
  assert.equal(t.listeners.length, 0);
  const android = system({ os: 'android' });
  android.push.startPushRegistration(CONFIG);
  await android.push.unregisterPush(CONFIG);
  await android.settle();
  assert.deepEqual(android.calls, []);
  assert.equal(android.listeners.length, 0);
});

function notifications(mocks: Record<string, unknown> = {}) {
  let response: unknown = null;
  let effect: (() => void) | undefined;
  const module = load('./notifications.ts', {
    'react-native': { AppState: { currentState: 'background' }, Platform: { OS: 'ios' } },
    react: { useEffect: (fn: () => void) => { effect = fn; }, useRef: (current: unknown) => ({ current }) },
    '../application/notification-payload.ts': load('../application/notification-payload.ts', {}),
    ...mocks,
    'expo-notifications': { useLastNotificationResponse: () => response, ...(mocks['expo-notifications'] as object) },
  });
  const tap = (data: unknown, id = 'n1') => { response = { notification: { request: { identifier: id, content: { data } }, date: 1 } }; };
  return { module, tap, run: () => effect?.() };
}

test('a tap on a server push opens the chat named in its data', () => {
  const t = notifications();
  const opened: string[] = [];
  t.tap({ kind: 'approval_request', href: '/sohbet/12' });
  t.module.useNotificationOpen((href: string) => opened.push(href));
  t.run();
  assert.deepEqual(opened, ['/sohbet/12']);
});

test('an untrusted payload is ignored', () => {
  const opened: string[] = [];
  for (const href of ['//evil.example', '/ayarlar', 'https://evil.example', '/sohbet/1/../x']) {
    const t = notifications();
    t.tap({ href }, href);
    t.module.useNotificationOpen((value: string) => opened.push(value));
    t.run();
  }
  assert.deepEqual(opened, []);
});

test('a notification is never shown over the screen that is already open (local or server push)', async () => {
  let handler: { handleNotification: () => Promise<Record<string, boolean>> } | undefined;
  const t = notifications({ 'expo-notifications': { setNotificationHandler: (value: typeof handler) => { handler = value; } } });
  t.module.configureNotifications();
  // JSON: objects made inside the vm are of another realm.
  assert.deepEqual(JSON.parse(JSON.stringify(await handler!.handleNotification())), { shouldShowBanner: false, shouldShowList: false, shouldPlaySound: false, shouldSetBadge: false });
});

test('the permission answer "yes" hands the token to the server; "no" does not', async () => {
  for (const [grant, expected] of [[true, 1], [false, 0]] as const) {
    let granted = 0;
    const t = notifications({
      './push.ts': { pushPermissionGranted: () => { granted += 1; } },
      'expo-notifications': {
        getPermissionsAsync: async () => ({ granted: false, canAskAgain: true }),
        requestPermissionsAsync: async () => ({ granted: grant }),
      },
    });
    assert.equal(await t.module.ensureNotificationPermission(), grant);
    assert.equal(granted, expected);
  }
});

test('expo-application cannot be resolved: sandbox is assumed and the token is still registered, without a crash', async () => {
  const t = system({ noApplication: true });
  t.push.startPushRegistration(CONFIG);
  await t.settle();
  assert.deepEqual(JSON.parse(JSON.stringify(t.puts)), [{ provider: 'apns', environment: 'sandbox', token: TOKEN_A }]);
});

test('leaving the pairing with the server away keeps the removal; the next open retries it before registering', async () => {
  const t = system({ failDelete: true });
  t.push.startPushRegistration(CONFIG);
  await t.settle();
  await t.push.unregisterPush(CONFIG);
  assert.equal(t.stored.size, 1);
  assert.doesNotMatch([...t.stored.values()].join(' '), new RegExp(TOKEN_A));
  t.push.startPushRegistration({ ...CONFIG, sessionId: 'mobile-d2' });
  await t.settle();
  assert.deepEqual(t.calls, ['PUT', 'DELETE', 'DELETE']);
  t.fail.delete = false;
  t.push.startPushRegistration({ ...CONFIG, sessionId: 'mobile-d3' });
  await t.settle();
  assert.deepEqual(t.calls, ['PUT', 'DELETE', 'DELETE', 'DELETE', 'PUT']);
});
