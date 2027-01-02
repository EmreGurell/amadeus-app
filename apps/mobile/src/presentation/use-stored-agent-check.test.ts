import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test, { afterEach, beforeEach } from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import type { Agent, BrandAccount, ChatSessionRecord, ModelCatalog } from '../domain/entities.ts';
import * as chatRequest from '../application/chat-request.ts';
import * as connection from '../application/connection-key.ts';
import * as agentEffort from '../application/native-agent-effort.ts';
import * as brands from '../application/native-brands.ts';

// H3.1d-2 fix 2: a stored agent chat with an effort builds its session only once the agent as it is now is known (agent
// list, native brand list, its model's levels), under one deadline. Rendered with a minimal React stand-in, fake
// fetchers and a fake clock (no native runtime, no network).
interface Fetchers {
  apiBrands: () => Promise<string[]>;
  accounts: () => Promise<BrandAccount[]>;
  models: (brand: string, accountId: string) => Promise<ModelCatalog>;
}

function fakeClock() {
  let now = 0;
  let nextId = 1;
  const timers = new Map<number, { at: number; run: () => void }>();
  let started = 0;
  return {
    setTimeout(run: () => void, ms: number) { started += 1; const id = nextId++; timers.set(id, { at: now + ms, run }); return id; },
    clearTimeout(id: number) { timers.delete(id); },
    advance(ms: number) {
      now += ms;
      for (const [id, timer] of [...timers]) if (timer.at <= now) { timers.delete(id); timer.run(); }
    },
    get started() { return started; },
    get pending() { return timers.size; },
  };
}

function renderHook(fetchers: Fetchers, clock = fakeClock()) {
  const source = readFileSync(new URL('./hooks/use-stored-agent-check.ts', import.meta.url), 'utf8');
  const code = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS } }).outputText;
  const exports: Record<string, any> = {};
  const state: any[] = [];
  const deps: any[][] = [];
  const cleanups: Array<(() => void) | undefined> = [];
  const calls = { accounts: 0, models: 0 };
  let cursor = 0;
  // React semantics: a state set during render renders again at once; one set outside render (a timer, a promise) is an
  // extra render, counted in `updates` (a set to the value it already has is skipped, as React does).
  let rendering = false;
  let dirty = false;
  let updates = 0;
  const mocks: Record<string, unknown> = {
    react: {
      useState(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = initial;
        return [state[index], (value: any) => {
          if (Object.is(state[index], value)) return;
          state[index] = value;
          if (rendering) dirty = true; else updates += 1;
        }];
      },
      useRef(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = { current: initial };
        return state[index];
      },
      useEffect(effect: () => (() => void) | undefined, list: any[]) {
        const index = cursor++;
        if (!deps[index] || list.some((value, i) => !Object.is(value, deps[index]![i]))) {
          cleanups[index]?.();
          deps[index] = list;
          cleanups[index] = effect() ?? undefined;
        }
      },
      useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot(),
    },
    '../../application/chat-request.ts': chatRequest,
    '../../application/connection-key.ts': connection,
    '../../application/native-agent-effort.ts': agentEffort,
    '../../application/native-brands.ts': brands,
    '../container.ts': { container: {
      providers: { apiBrands: fetchers.apiBrands },
      modelCatalog: {
        accounts: () => { calls.accounts += 1; return fetchers.accounts(); },
        models: (_config: unknown, brand: string, accountId: string) => { calls.models += 1; return fetchers.models(brand, accountId); },
      },
    } },
  };
  runInNewContext(code, { exports, setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout, require: (id: string) => {
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  const render = (stored: ChatSessionRecord | null, agents: Agent[], status: 'loading' | 'ready' | 'error', cfg = config) => {
    let result: chatRequest.StoredAgentCheck | null = null;
    for (let pass = 0; pass < 10; pass += 1) {
      cursor = 0;
      rendering = true;
      dirty = false;
      try { result = exports.useStoredAgentCheck(cfg, stored, agents, status, 3000) as chatRequest.StoredAgentCheck | null; } finally { rendering = false; }
      if (!dirty) break;
    }
    return result;
  };
  const unmount = () => { for (const cleanup of cleanups) cleanup?.(); cleanups.length = 0; };
  return { render, clock, calls, unmount, get updates() { return updates; } };
}

const config = { baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' };
const settle = () => new Promise<void>((resolve) => setImmediate(resolve));
const never = <T,>() => new Promise<T>(() => {});
const record = (extra: Partial<ChatSessionRecord>): ChatSessionRecord => ({
  id: 7, title: 't', createdAt: '', chatProjectId: null, parentSessionId: null, agentId: 'n1', brand: 'deepseek',
  model: null, accountId: null, effort: 'high', fast: false, cliSessionId: 'c', projectId: null, adhocWorkdir: null, approvalMode: null, ...extra,
});
const nativeAgent: Agent = { id: 'n1', name: 'N', brand: 'deepseek', task: '', model: 'ds-r1' };
const accounts: BrandAccount[] = [{ id: 'acc', brand: 'deepseek', active: true }];
const catalog = (efforts: string[]): ModelCatalog => ({ accountId: 'acc', models: [{ id: 'ds-r1', label: 'R1', efforts }] });
const fetchersWith = (extra: Partial<Fetchers>): Fetchers => ({
  apiBrands: async () => ['deepseek', 'openrouter'], accounts: async () => accounts, models: async () => catalog(['low', 'high']), ...extra,
});
const request = (stored: ChatSessionRecord, check: chatRequest.StoredAgentCheck | null) => chatRequest.requestForRecord(stored, null, check ?? undefined);

const warn = console.warn;
beforeEach(() => { brands.resetNativeBrands(); console.warn = () => {}; });
afterEach(() => { console.warn = warn; brands.resetNativeBrands(); });

test('a native agent turned into a bridge under the same id: the reopened chat sends no effort, without reading levels', async () => {
  const { render, calls } = renderHook(fetchersWith({}));
  const stored = record({});
  assert.equal(render(stored, [], 'loading'), null);
  await settle();
  const check = render(stored, [{ id: 'n1', name: 'N', brand: 'codex', task: '' }], 'ready');
  assert.deepEqual(check, { kind: 'found', agent: { id: 'n1', name: 'N', brand: 'codex', task: '' }, efforts: [] });
  assert.deepEqual(request(stored, check), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1' });
  assert.equal(calls.models, 0);
});

test('an agent still native: its model levels are read and the effort goes', async () => {
  const { render, calls } = renderHook(fetchersWith({}));
  const stored = record({});
  render(stored, [], 'loading');
  await settle();
  assert.equal(render(stored, [nativeAgent], 'ready'), null);
  await settle();
  const check = render(stored, [nativeAgent], 'ready');
  assert.deepEqual(request(stored, check), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1', effort: 'high' });
  assert.equal(calls.models, 1);
});

test('a native agent moved to a model without the stored level drops it; levels that cannot be read let it go', async () => {
  const lacking = renderHook(fetchersWith({ models: async () => catalog(['low']) }));
  const stored = record({});
  lacking.render(stored, [], 'loading');
  await settle();
  lacking.render(stored, [nativeAgent], 'ready');
  await settle();
  assert.deepEqual(request(stored, lacking.render(stored, [nativeAgent], 'ready')), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1' });

  brands.resetNativeBrands();
  const failing = renderHook(fetchersWith({ models: async () => { throw new Error('Offline'); } }));
  failing.render(stored, [], 'loading');
  await settle();
  failing.render(stored, [nativeAgent], 'ready');
  await settle();
  assert.deepEqual(request(stored, failing.render(stored, [nativeAgent], 'ready')), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1', effort: 'high' });
});

test('a deleted agent: no effort, decided as soon as the agent list is in', async () => {
  const { render } = renderHook(fetchersWith({ apiBrands: never }));
  const stored = record({});
  assert.equal(render(stored, [], 'loading'), null);
  const check = render(stored, [{ id: 'other', name: 'O', brand: 'deepseek', task: '' }], 'ready');
  assert.deepEqual(check, { kind: 'missing' });
  assert.deepEqual(request(stored, check), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1' });
});

test('an agent list that fails leaves the stored brand and the brand list to decide', async () => {
  const { render } = renderHook(fetchersWith({}));
  const stored = record({});
  const check = render(stored, [], 'error');
  assert.deepEqual(check, { kind: 'unknown' });
  assert.deepEqual(request(stored, check), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1', effort: 'high' });
});

test('one deadline covers every list: lists coming in late do not restart it', async () => {
  const { render, clock } = renderHook(fetchersWith({ models: never }));
  const stored = record({});
  assert.equal(render(stored, [], 'loading'), null);
  assert.equal(clock.started, 1);
  clock.advance(2000);
  await settle();
  // The agent list is in after 2 s, the brand list too; the levels never come.
  assert.equal(render(stored, [nativeAgent], 'ready'), null);
  await settle();
  assert.equal(render(stored, [nativeAgent], 'ready'), null);
  assert.equal(clock.started, 1);
  clock.advance(1000);
  const check = render(stored, [nativeAgent], 'ready');
  assert.deepEqual(check, { kind: 'found', agent: nativeAgent, efforts: null });
  assert.deepEqual(request(stored, check), { wait_for_account: true, approval_mode: 'ask', agent_id: 'n1', effort: 'high' });
  // Settled: the timer is gone with no further render, and the answer stays.
  assert.equal(clock.pending, 0);
});

test('a decision clears the timer by itself: the deadline passing later renders nothing and sets no state', async () => {
  const hook = renderHook(fetchersWith({}));
  const { render, clock } = hook;
  const stored = record({});
  render(stored, [], 'loading');
  await settle();
  const check = render(stored, [{ id: 'n1', name: 'N', brand: 'codex', task: '' }], 'ready');
  assert.equal(check?.kind, 'found');
  // Decided without waiting: no extra render() to clean up after it.
  assert.equal(clock.pending, 0);
  const before = hook.updates;
  clock.advance(3000);
  assert.equal(hook.updates, before);
  assert.equal(clock.pending, 0);
  assert.equal(render(stored, [], 'loading')?.kind, 'found');
});

test('unmounting clears the pending deadline', () => {
  const { render, clock, unmount } = renderHook(fetchersWith({ apiBrands: never }));
  assert.equal(render(record({}), [], 'loading'), null);
  assert.equal(clock.pending, 1);
  unmount();
  assert.equal(clock.pending, 0);
});

test('an agent list still loading at the deadline: the stored brand decides', () => {
  const { render, clock } = renderHook(fetchersWith({ apiBrands: never }));
  const stored = record({});
  assert.equal(render(stored, [], 'loading'), null);
  clock.advance(3000);
  assert.deepEqual(render(stored, [], 'loading'), { kind: 'unknown' });
  // The first answer stays even when the list arrives later (the session was built with it).
  assert.deepEqual(render(stored, [{ id: 'n1', name: 'N', brand: 'codex', task: '' }], 'ready'), { kind: 'unknown' });
});

test('a chat without a stored effort, and a brand chat, do not wait or read anything', () => {
  let read = 0;
  const { render, clock, calls } = renderHook(fetchersWith({ apiBrands: async () => { read += 1; return []; } }));
  for (const stored of [record({ effort: null }), record({ agentId: null, brand: 'claude', effort: 'high' }), record({ agentId: null, brand: 'codex', effort: 'xhigh' })]) {
    // Made inside the hook's (vm) realm: compared by field.
    assert.equal(render(stored, [], 'loading')?.kind, 'unknown');
  }
  assert.equal(clock.started, 0);
  assert.equal(read, 0);
  assert.deepEqual(calls, { accounts: 0, models: 0 });
  assert.deepEqual(request(record({ agentId: null, brand: 'claude', effort: 'high', model: 'm' }), { kind: 'unknown' }),
    { wait_for_account: true, approval_mode: 'ask', brand: 'claude', model: 'm', effort: 'high' });
});
