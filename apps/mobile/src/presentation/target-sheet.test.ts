import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import * as picker from './model-picker.ts';
import * as targets from '../application/chat-target.ts';
import * as nativeEffort from '../application/native-agent-effort.ts';
import * as connection from '../application/connection-key.ts';
import * as theme from './theme.ts';
import { HttpStatusError } from '../data/http-client.ts';

// Render the real TSX with host components substituted: no native runtime or Metro is needed.
interface Element { type: string; props: Record<string, any> }
function renderModule(file: string, mocks: Record<string, unknown>) {
  const source = readFileSync(new URL(file, import.meta.url), 'utf8');
  const code = ts.transpileModule(source, { compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX } }).outputText;
  const exports: Record<string, any> = {};
  const jsx = (type: string, props: Element['props']) => ({ type, props });
  runInNewContext(code, { setTimeout() {}, exports, require: (id: string) => {
    if (id === 'react/jsx-runtime') return { jsx, jsxs: jsx };
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return exports;
}
const native = {
  StyleSheet: { create: (styles: unknown) => styles },
  Modal: 'Modal', KeyboardAvoidingView: 'KeyboardAvoidingView', View: 'View', Pressable: 'Pressable', ScrollView: 'ScrollView', Text: 'Text',
  Platform: { OS: 'ios' }, useWindowDimensions: () => ({ height: 800 }),
};
const flatten = (styles: any): any => Array.isArray(styles) ? Object.assign({}, ...styles.filter(Boolean).map(flatten)) : styles;

function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children), ...nodes(root.props?.header)];
}
function harness(overrides: Record<string, any> = {}) {
  const state: any[] = [];
  const dependencies: any[][] = [];
  let cursor = 0;
  let dirty = false;
  let effects: Array<() => void> = [];
  const loaded: string[] = [];
  const picked: unknown[] = [];
  let accountsRequested = 0;
  let closed = 0;
  const props = {
    visible: true, onClose() { closed++; },
    agents: [{ id: 'a', name: '\u0130\u0073\u0074\u0061\u006e\u0062\u0075\u006c Planner', brand: 'claude', task: 'not searched' }, { id: 'local', name: 'Local', brand: 'ollama', task: '' }],
    accounts: [{ id: 'c1', brand: 'claude', active: true }], accountsFailed: false,
    catalogs: { claude: { accountId: 'c1', models: [{ id: 'opus-id', label: 'Opus 9', efforts: ['high'] }] } }, status: {},
    current: null, ensure(brand: string) { loaded.push(brand); }, ensureAccounts() { accountsRequested++; },
    onSelect(target: unknown) { picked.push(target); }, ...overrides,
  };
  const { TargetSheet } = renderModule('./components/TargetSheet.tsx', {
    react: {
      useState(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = typeof initial === 'function' ? initial() : initial;
        return [state[index], (value: any) => { if (state[index] !== value) { state[index] = value; dirty = true; } }];
      },
      useRef(initial: any) { const index = cursor++; return state[index] ??= { current: initial }; },
      useEffect(effect: () => void, deps: any[]) {
        const index = cursor++;
        if (!dependencies[index] || deps.some((value, i) => !Object.is(value, dependencies[index]![i]))) {
          dependencies[index] = deps; effects.push(effect);
        }
      },
    },
    'react-native': { ...native, TextInput: 'TextInput' }, './Icon.tsx': { Icon: 'Icon' },
    '../font.ts': { font: {}, sans }, '../theme.ts': theme, '../model-picker.ts': picker,
    './AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' }, './BottomSheet.tsx': { BottomSheet: 'BottomSheet' }, './SheetRow.tsx': { SheetRow: 'SheetRow' },
    './ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' }, '../../application/chat-target.ts': targets,
  });
  const render = (): Element => {
    cursor = 0; dirty = false; effects = [];
    const tree = TargetSheet(props);
    effects.forEach((effect) => effect());
    return dirty ? render() : tree;
  };
  return { props, render, loaded, picked, accountsRequested: () => accountsRequested, closed: () => closed };
}
const tabs = (tree: Element) => nodes(tree).filter((node) => node.props.accessibilityRole === 'tab');
const rows = (tree: Element) => nodes(tree).filter((node) => node.type === 'SheetRow');
const input = (tree: Element) => nodes(tree).find((node) => node.type === 'TextInput')!;

test('accounts arriving after open resolve the initial provider without overriding a manually chosen tab', () => {
  for (const manual of [false, true]) {
    const h = harness({ accounts: null, catalogs: {}, current: { kind: 'brand', brand: 'claude' } });
    assert.equal(tabs(h.render())[3]!.props.accessibilityState.selected, true);
    if (manual) tabs(h.render())[3]!.props.onPress();
    h.props.accounts = [{ id: 'c1', brand: 'claude', active: true }];
    assert.equal(tabs(h.render())[manual ? 3 : 0]!.props.accessibilityState.selected, true);
    assert.deepEqual(h.loaded, manual ? [] : ['claude']);
  }
});

test('selected rows and tabs scroll into view without animated jumps', () => {
  const h = harness({ current: { kind: 'brand', brand: 'claude', model: 'opus-id' } });
  const tree = h.render();
  const movements: unknown[] = [];
  tree.props.scrollRef.current = { scrollTo: (args: unknown) => movements.push(args) };
  const selected = nodes(tree).find((node) => node.type === 'View' && node.props.children?.type === 'SheetRow' && node.props.children.props.selected)!;
  selected.props.onLayout({ nativeEvent: { layout: { y: 260 } } });
  assert.equal((movements[0] as any).y, 260);
  assert.equal((movements[0] as any).animated, false);
  const strip = nodes(tree.props.header).find((node) => node.type === 'ScrollView')!;
  strip.props.ref.current = { scrollTo: (args: unknown) => movements.push(args) };
  tabs(tree)[0]!.props.onLayout({ nativeEvent: { layout: { x: 80 } } });
  assert.equal((movements[1] as any).x, 80);
  assert.equal((movements[1] as any).animated, false);
});

test('fixed sheet has horizontal tabs and search in the pinned header; unsupported/inactive brands are disabled', () => {
  const h = harness();
  const tree = h.render();
  assert.equal(tree.props.fixedHeight, true);
  assert.deepEqual(tabs(tree).map((node) => nodes(node).find((child) => child.type === 'Text')!.props.children), ['Claude', 'Codex', 'Ollama', 'Ajanlar']);
  assert.deepEqual(tabs(tree).map((node) => node.props.accessibilityState.disabled), [false, true, true, false]);
  assert.equal(tabs(tree)[3]!.props.accessibilityState.selected, true);
  assert.ok(nodes(tree.props.header).some((node) => node.type === 'ScrollView' && node.props.horizontal));
  assert.equal(input(tree).props.placeholder, 'Ajan veya model ara…');
  for (const tab of tabs(tree)) assert.ok(flatten(tab.props.style).minHeight >= 40);
  assert.deepEqual(rows(tree).map((row) => row.props.label), ['\u0130\u0073\u0074\u0061\u006e\u0062\u0075\u006c Planner']);
  assert.equal(h.accountsRequested(), 1);
  rows(tree)[0]!.props.onPress();
  assert.equal(h.closed(), 1);
  assert.equal((h.picked[0] as any).agent.id, 'a');
});

test('picking the chosen agent again keeps its effort; another agent starts without one', () => {
  const agents = [{ id: 'n', name: 'Native', brand: 'deepseek', task: '' }, { id: 'a', name: 'Bridge', brand: 'claude', task: '' }];
  const asked: string[] = [];
  const h = harness({ agents, current: { kind: 'agent', agent: agents[0], effort: 'high' },
    agentEfforts: (agent: { id: string }) => { asked.push(agent.id); return agent.id === 'n' ? ['low', 'high'] : []; } });
  rows(h.render()).find((row) => row.props.label === 'Native')!.props.onPress();
  rows(h.render()).find((row) => row.props.label === 'Bridge')!.props.onPress();
  assert.deepEqual(h.picked, [{ kind: 'agent', agent: agents[0], effort: 'high' }, { kind: 'agent', agent: agents[1] }]);
  assert.deepEqual(asked, ['n', 'a']);
});

// H3.1d-2 fix 1: the effort is kept only while the agent's list (as loaded now) offers it; no list keeps none.
test('re-picking the same agent drops its effort when its list no longer offers it or is not loaded', () => {
  const agent = { id: 'n', name: 'Native', brand: 'deepseek', task: '' };
  for (const agentEfforts of [() => ['low'], () => null, undefined]) {
    const h = harness({ agents: [agent], current: { kind: 'agent', agent, effort: 'high' }, ...(agentEfforts ? { agentEfforts } : {}) });
    rows(h.render()).find((row) => row.props.label === 'Native')!.props.onPress();
    assert.deepEqual(h.picked, [{ kind: 'agent', agent }]);
  }
});

test('search filters only the tab by agent brand or model ID, persists on tab change, and resets on reopen', () => {
  const h = harness();
  input(h.render()).props.onChangeText('ID');
  assert.equal(rows(h.render()).length, 0);
  assert.ok(nodes(h.render()).some((node) => node.props.children === 'Sonuç yok'));
  tabs(h.render())[0]!.props.onPress();
  assert.equal(input(h.render()).props.value, 'ID');
  assert.deepEqual(rows(h.render()).map((row) => row.props.label), ['Opus 9']);
  input(h.render()).props.onChangeText('not searched');
  tabs(h.render())[3]!.props.onPress();
  assert.equal(rows(h.render()).length, 0);
  input(h.render()).props.onChangeText('CLAUDE');
  assert.equal(rows(h.render()).length, 1);
  h.props.visible = false; h.render(); h.props.visible = true;
  assert.equal(input(h.render()).props.value, '');
});

test('current provider opens directly; model selection pins the account and preserves compatible effort, default clears pin', () => {
  const h = harness({ current: { kind: 'brand', brand: 'claude', model: 'opus-id', accountId: 'c1', effort: 'high' } });
  assert.equal(tabs(h.render())[0]!.props.accessibilityState.selected, true);
  assert.equal(rows(h.render())[1]!.props.selected, true);
  rows(h.render())[1]!.props.onPress();
  assert.deepEqual(h.picked[0], { kind: 'brand', brand: 'claude', model: 'opus-id', accountId: 'c1', effort: 'high' });
  rows(h.render())[0]!.props.onPress();
  assert.deepEqual(h.picked[1], { kind: 'brand', brand: 'claude', effort: 'high' });
});

test('catalog loading and retry preserve the selectable default; account errors keep their retry', () => {
  const h = harness({ current: { kind: 'brand', brand: 'claude' }, catalogs: {} });
  assert.ok(nodes(h.render()).some((node) => node.props.children === 'Modeller yükleniyor…'));
  assert.deepEqual(h.loaded, ['claude']);
  h.props.status = { claude: 'error' };
  assert.ok(nodes(h.render()).some((node) => node.props.children === 'Modeller yüklenemedi'));
  rows(h.render()).find((row) => row.props.label === 'Tekrar dene')!.props.onPress();
  assert.deepEqual(h.loaded, ['claude', 'claude']);
  rows(h.render()).find((row) => row.props.label === 'Varsayılan')!.props.onPress();
  assert.deepEqual(h.picked[0], { kind: 'brand', brand: 'claude' });
  const failed = harness({ accounts: null, accountsFailed: true });
  rows(failed.render()).find((row) => row.props.label === 'Tekrar dene')!.props.onPress();
  assert.equal(failed.accountsRequested(), 2);
  assert.ok(nodes(failed.render()).some((node) => node.props.children === 'Hesaplar yüklenemedi'));
});

test('invalid account session uses the desktop environment message and offers retry without settings', () => {
  const h = harness({ current: { kind: 'brand', brand: 'claude' }, catalogs: {}, status: { claude: 'session-invalid' } });
  const tree = h.render();
  assert.ok(nodes(tree).some((node) => node.props.children === 'Seçilen ortamda hesap oturumu geçersiz.'));
  assert.ok(!nodes(tree).some((node) => ['Modeller yüklenemedi', 'Modeller yükleniyor…'].includes(node.props.children)));
  assert.deepEqual(rows(tree).map((row) => row.props.label), ['Tekrar dene', 'Varsayılan']);
  assert.deepEqual(h.loaded, []);
  rows(tree)[0]!.props.onPress();
  assert.deepEqual(h.loaded, ['claude']);
});

test('catalog hook distinguishes HTTP 409, preserves other errors, and recovers on retry', async () => {
  for (const failure of [new HttpStatusError(409, 'Expired'), new HttpStatusError(500, 'Unavailable'), new Error('Offline')]) {
    const state: any[] = [];
    let cursor = 0;
    let fail = true;
    const catalog = { accountId: 'c1', models: [] };
    const { useModelCatalogs } = renderModule('./hooks/use-model-catalogs.ts', {
      react: {
        useState(initial: any) {
          const index = cursor++;
          if (!(index in state)) state[index] = initial;
          return [state[index], (value: any) => { state[index] = typeof value === 'function' ? value(state[index]) : value; }];
        },
        useRef(initial: any) { const index = cursor++; return state[index] ??= { current: initial }; },
        useCallback: (callback: unknown) => callback,
      },
      '../../application/chat-target.ts': targets,
      '../../application/native-agent-effort.ts': nativeEffort,
      '../../application/connection-key.ts': connection,
      '../../data/http-client.ts': { HttpStatusError },
      '../container.ts': { container: { modelCatalog: {
        accounts: async () => [{ id: 'c1', brand: 'claude', active: true }],
        models: async () => { if (fail) throw failure; return catalog; },
      } } },
    });
    const render = () => { cursor = 0; return useModelCatalogs({ baseUrl: 'https://example.test', deviceToken: 'tok' }); };
    render().ensure('claude');
    assert.equal(render().status.claude, 'loading');
    await new Promise<void>((resolve) => setImmediate(resolve));
    assert.equal(render().status.claude, failure instanceof HttpStatusError && failure.status === 409 ? 'session-invalid' : 'error');
    fail = false;
    render().ensure('claude');
    assert.equal(render().status.claude, 'loading');
    await new Promise<void>((resolve) => setImmediate(resolve));
    assert.equal(render().status.claude, 'ready');
    assert.equal(render().catalogs.claude, catalog);
  }
});

// H3.1d-2: a native agent's own list (its account, its model) for its effort levels; a Claude agent reads nothing.
test('catalog hook loads a native agent list per account, skips bridge agents, and retries after a failure', async () => {
  const state: any[] = [];
  let cursor = 0;
  let fail = true;
  const requests: string[] = [];
  const catalog = { accountId: 'ds-2', models: [{ id: 'reasoner', label: 'Reasoner', efforts: ['low', 'high'] }] };
  const { useModelCatalogs } = renderModule('./hooks/use-model-catalogs.ts', {
    react: {
      useState(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = initial;
        return [state[index], (value: any) => { state[index] = typeof value === 'function' ? value(state[index]) : value; }];
      },
      useRef(initial: any) { const index = cursor++; return state[index] ??= { current: initial }; },
      useCallback: (callback: unknown) => callback,
    },
    '../../application/chat-target.ts': targets,
    '../../application/native-agent-effort.ts': nativeEffort,
    '../../application/connection-key.ts': connection,
    '../../data/http-client.ts': { HttpStatusError },
    '../container.ts': { container: { modelCatalog: {
      accounts: async () => [{ id: 'ds-1', brand: 'deepseek', active: true, model: 'chat' }, { id: 'ds-2', brand: 'deepseek', active: true }, { id: 'c1', brand: 'claude', active: true }],
      models: async (_config: unknown, brand: string, accountId: string) => { requests.push(`${brand}/${accountId}`); if (fail) throw new Error('Offline'); return catalog; },
    } } },
  });
  const render = () => { cursor = 0; return useModelCatalogs({ baseUrl: 'https://example.test', deviceToken: 'tok' }); };
  const settle = () => new Promise<void>((resolve) => setImmediate(resolve));
  const native = { id: 'n', name: 'N', brand: 'deepseek', task: '', accountId: 'ds-2', model: 'reasoner' };
  render().ensureAgent({ id: 'b', name: 'B', brand: 'claude', task: '' });
  await settle();
  assert.deepEqual(requests, []);
  render().ensureAgent(native);
  await settle();
  assert.deepEqual(requests, ['deepseek/ds-2']);
  assert.deepEqual({ ...render().agentCatalogs }, {});
  assert.deepEqual(nativeEffort.agentEffortOptions(native, render().accounts, render().agentCatalogs), []);
  fail = false;
  render().ensureAgent(native);
  await settle();
  assert.deepEqual({ ...render().agentCatalogs }, { [nativeEffort.accountCatalogKey('deepseek', 'ds-2')]: catalog });
  assert.deepEqual(nativeEffort.agentEffortOptions(native, render().accounts, render().agentCatalogs), ['low', 'high']);
  render().ensureAgent(native);
  await settle();
  assert.deepEqual(requests, ['deepseek/ds-2', 'deepseek/ds-2']);
  // The brand tabs' catalogs are untouched by an agent's list.
  assert.deepEqual({ ...render().catalogs }, {});
});

// H3.1d-2 fix 1: another paired server (address or device token) with the same brand and account ids starts from
// nothing; a late answer from the previous server is not written into the new one's state.
test('catalog hook keeps accounts and lists per paired server and drops a late answer from the previous one', async () => {
  const state: any[] = [];
  let cursor = 0;
  const requests: string[] = [];
  const pending: Array<{ url: string; resolve: (value: unknown) => void }> = [];
  const deferred = (url: string) => new Promise((resolve) => { pending.push({ url, resolve }); });
  const { useModelCatalogs } = renderModule('./hooks/use-model-catalogs.ts', {
    react: {
      useState(initial: any) {
        const index = cursor++;
        if (!(index in state)) state[index] = initial;
        return [state[index], (value: any) => { state[index] = typeof value === 'function' ? value(state[index]) : value; }];
      },
      useRef(initial: any) { const index = cursor++; return state[index] ??= { current: initial }; },
      useCallback: (callback: unknown) => callback,
    },
    '../../application/chat-target.ts': targets,
    '../../application/native-agent-effort.ts': nativeEffort,
    '../../application/connection-key.ts': connection,
    '../../data/http-client.ts': { HttpStatusError },
    '../container.ts': { container: { modelCatalog: {
      accounts: async (config: { baseUrl: string }) => { requests.push(`${config.baseUrl} accounts`); return [{ id: 'ds-2', brand: 'deepseek', active: true }, { id: 'c1', brand: 'claude', active: true }]; },
      models: (config: { baseUrl: string }, brand: string, accountId: string) => { const url = `${config.baseUrl} ${brand}/${accountId}`; requests.push(url); return deferred(url); },
    } } },
  });
  const a = { baseUrl: 'https://a.test', deviceToken: 'tok', sessionId: 's' };
  const b = { baseUrl: 'https://b.test', deviceToken: 'tok', sessionId: 's' };
  let config = a;
  const render = () => { cursor = 0; return useModelCatalogs(config); };
  const settle = () => new Promise<void>((resolve) => setImmediate(resolve));
  const answer = (url: string, value: unknown) => pending.find((entry) => entry.url === url)!.resolve(value);
  const native = { id: 'n', name: 'N', brand: 'deepseek', task: '', accountId: 'ds-2', model: 'reasoner' };
  const catalogOf = (efforts: string[]) => ({ accountId: 'ds-2', models: [{ id: 'reasoner', label: 'R', efforts }] });
  const claudeOf = (label: string) => ({ accountId: 'c1', models: [{ id: 'opus', label, efforts: [] }] });
  const key = nativeEffort.accountCatalogKey('deepseek', 'ds-2');

  // Server A: the brand tab's list is in; the agent's list is still on its way.
  render().ensure('claude');
  render().ensureAgent(native);
  await settle();
  answer('https://a.test claude/c1', claudeOf('A'));
  await settle();
  assert.equal(render().catalogs.claude.models[0].label, 'A');
  assert.equal(render().status.claude, 'ready');

  // Server B (same ids): nothing of A is shown, and B's lists are read again (accounts included).
  config = b;
  assert.equal(render().accounts, null);
  assert.deepEqual({ ...render().catalogs }, {});
  assert.deepEqual({ ...render().status }, {});
  assert.deepEqual({ ...render().agentCatalogs }, {});
  assert.equal(render().catalogs, render().catalogs, 'stable empty data between renders');
  render().ensure('claude');
  render().ensureAgent(native);
  await settle();
  assert.deepEqual(requests.filter((entry) => entry.endsWith('accounts')), ['https://a.test accounts', 'https://b.test accounts']);
  answer('https://b.test deepseek/ds-2', catalogOf(['low']));
  answer('https://b.test claude/c1', claudeOf('B'));
  await settle();
  // A's late answer for the same brand / account key is dropped.
  answer('https://a.test deepseek/ds-2', catalogOf(['low', 'high', 'max']));
  await settle();
  assert.deepEqual(render().agentCatalogs[key], catalogOf(['low']));
  assert.deepEqual(nativeEffort.agentEffortOptions(native, render().accounts, render().agentCatalogs), ['low']);
  assert.equal(render().catalogs.claude.models[0].label, 'B');
  // B's agent list counts as loaded for B: choosing the agent again reads nothing more.
  render().ensureAgent(native);
  await settle();
  assert.equal(requests.filter((entry) => entry === 'https://b.test deepseek/ds-2').length, 1);

  // Another device token on the same address is another server too.
  config = { ...b, deviceToken: 'other' };
  assert.deepEqual({ ...render().agentCatalogs }, {});
  assert.deepEqual({ ...render().catalogs }, {});
});

test('fixed sheet keeps the 78 percent frame and scrolls internally with safe-area and keyboard handling', () => {
  for (const fixedHeight of [false, true]) for (const scenario of [
    { os: 'ios', rootHeight: 800, keyboard: 0, lift: 0 },
    { os: 'ios', rootHeight: 800, keyboard: 300, lift: 300 },
    { os: 'android', rootHeight: 800, keyboard: 300, lift: 300 },
    { os: 'android', rootHeight: 500, keyboard: 300, lift: 0 },
  ]) {
    // Every setting of the gesture gives the gesture itself.
    const drag: any = new Proxy({}, { get: (_target, name) => (handler: unknown) => { handlers[String(name)] = handler as never; return drag; } });
    const handlers: Record<string, (event: object, done?: boolean) => void> = {};
    const moved: number[] = [];
    const { BottomSheet } = renderModule('./components/BottomSheet.tsx', {
      'react-native-gesture-handler': { Gesture: { Pan: () => drag }, GestureDetector: 'GestureDetector', GestureHandlerRootView: 'GestureHandlerRootView', ScrollView: 'ScrollView' },
      react: { useState: () => [scenario.rootHeight, () => {}], useEffect: () => {}, useRef: (current: unknown) => ({ current }) },
      'react-native': { ...native, Animated: { View: 'Animated.View', Value: class { interpolate() { return 0; } setValue(to: number) { moved.push(to); } }, spring: () => ({ start() {} }), timing: () => ({ start: (done: () => void) => done() }) }, useWindowDimensions: () => ({ height: 800 }), Platform: { OS: scenario.os } },
      'react-native-safe-area-context': { useSafeAreaInsets: () => ({ bottom: 34 }) },
      '../hooks/use-keyboard-height.ts': { useKeyboardHeight: () => scenario.keyboard },
      '../font.ts': { font: {}, sans }, '../theme.ts': theme,
    });
    let closed = 0;
    const header = { type: 'PinnedHeader', props: {} };
    const scrollRef = { current: null };
    const modal: Element = BottomSheet({ visible: true, fixedHeight, onClose() { closed += 1; }, children: 'content', header, scrollRef });
    const root: Element = modal.props.children.props.children;
    assert.equal(root.type, scenario.os === 'ios' ? 'KeyboardAvoidingView' : 'View');
    assert.equal(root.props.behavior, scenario.os === 'ios' ? 'padding' : undefined);
    assert.equal(flatten(root.props.style).paddingBottom, scenario.lift);
    const sheet: Element = root.props.children[1].props.children;
    const style = flatten(sheet.props.style);
    assert.equal(style.maxHeight, '78%');
    assert.equal(style.height, fixedHeight ? '78%' : undefined);
    assert.equal(style.paddingBottom, 34 + theme.spacing.md);
    assert.equal(sheet.props.children.at(-2), header);
    const scroll: Element = sheet.props.children.at(-1);
    assert.equal(scroll.props.ref, scrollRef);
    assert.equal(scroll.type, 'ScrollView');
    assert.equal(scroll.props.keyboardShouldPersistTaps, 'handled');
    if (fixedHeight) assert.equal(flatten(scroll.props.style).flex, 1);
    assert.equal(scroll.props.children, 'content');
    // A short pull comes back; a long or a quick one closes. While the content still scrolls, only what follows its top counts.
    const pull = (to: number, velocityY = 0) => { handlers.onStart!({}); handlers.onUpdate!({ translationY: 8 }); handlers.onUpdate!({ translationY: to }); handlers.onEnd!({ translationY: to, velocityY }); };
    pull(60);
    assert.equal(closed, 0);
    assert.equal(moved.at(-1), 52);
    pull(60, 1500);
    pull(200);
    assert.equal(closed, 2);
    scroll.props.onScroll({ nativeEvent: { contentOffset: { y: 90 } } });
    pull(200);
    assert.equal(closed, 2);
    assert.equal(moved.at(-1), 0);
  }
});
