import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';

// Drives the real hook with a minimal hook runtime: state slots by call order, callbacks as-is, effects ignored
// (the tests call refresh themselves).
function harness(api: { sessions: () => Promise<unknown>; projects: () => Promise<unknown>; agents: () => Promise<unknown> }) {
  const states: unknown[] = [];
  let index = 0;
  const react = {
    useState: (initial: unknown) => {
      const at = index++;
      if (!(at in states)) states[at] = initial;
      return [states[at], (next: unknown) => { states[at] = next; }];
    },
    useCallback: (fn: unknown) => fn,
    useEffect: () => {},
  };
  const code = ts.transpileModule(readFileSync(new URL('./hooks/use-sidebar-data.ts', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS },
  }).outputText;
  const exports: Record<string, any> = {};
  const container = { chatLibrary: { sessions: api.sessions, projects: api.projects }, agents: { list: api.agents } };
  runInNewContext(code, { exports, require(id: string) {
    if (id === 'react') return react;
    if (id === '../container.ts') return { container };
    throw new Error(`Unexpected import: ${id}`);
  } });
  const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret' };
  return () => { index = 0; return exports.useSidebarData(config); };
}
const tick = () => new Promise((resolve) => setImmediate(resolve));
const ids = (agents: Array<{ id: string }>) => agents.map((agent) => agent.id);

test('sessions and projects become ready while the agent request still hangs', async () => {
  const render = harness({
    sessions: async () => [{ id: 1 }], projects: async () => [{ project: { id: 2 } }], agents: () => new Promise(() => {}),
  });
  await render().refresh();
  const state = render();
  assert.equal(state.status, 'ready');
  assert.equal(state.sessions.length, 1);
  assert.equal(state.projects.length, 1);
  assert.equal(state.agents.length, 0);
});

test('a failed agent load keeps the last agent list and does not fail the drawer', async () => {
  let fail = false;
  const render = harness({
    sessions: async () => [], projects: async () => [],
    agents: async () => { if (fail) throw new Error('offline'); return [{ id: 'coder', name: 'Coder' }]; },
  });
  await render().refresh();
  await tick();
  assert.deepEqual(ids(render().agents), ['coder']);
  fail = true;
  await render().refresh();
  await tick();
  const state = render();
  assert.equal(state.status, 'ready');
  assert.deepEqual(ids(state.agents), ['coder']);
});
