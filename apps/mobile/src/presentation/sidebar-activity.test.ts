import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { sans } from './font-family.ts';
import * as activity from '../application/chat-activity.ts';
import * as places from '../domain/places.ts';
import * as theme from './theme.ts';
import * as navigation from './navigation.ts';
import * as sidebarModel from './sidebar-model.ts';
import * as providerBrand from '../application/provider-brand.ts';
import * as chatListModel from './chat-list-row-model.ts';

interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function renderModule(file: string, mocks: Record<string, unknown>) {
  const code = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  const exports: Record<string, any> = {};
  runInNewContext(code, { exports, require(id: string) {
    if (id === 'react/jsx-runtime') return { jsx, jsxs: jsx };
    if (!(id in mocks)) throw new Error(`Unexpected import: ${id}`);
    return mocks[id];
  } });
  return exports;
}
const native = { StyleSheet: { create: (s: unknown) => s }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity' };
const flatten = (s: any): any => Array.isArray(s) ? Object.assign({}, ...s.filter(Boolean).map(flatten)) : s;
function nodes(root: any): Element[] {
  if (!root || typeof root !== 'object') return [];
  if (Array.isArray(root)) return root.flatMap(nodes);
  return [root, ...nodes(root.props?.children)];
}
const sections = renderModule('./components/sidebar/SidebarSections.tsx', {
  react: { useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot() },
  'react-native': native, '../Icon.tsx': { Icon: 'Icon' }, '../AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' }, '../ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' }, '../Section.tsx': { Section: 'Section' },
  '../../../application/chat-activity.ts': activity, '../../../domain/places.ts': places,
  '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': navigation,
  '../../sidebar-model.ts': sidebarModel, '../Motion.tsx': { tick() {} },
  '../../container.ts': { unread: { subscribe: () => () => {}, getSnapshot: () => null, isUnread: (chat: { title?: string }) => chat.title === 'Yeni yanıt' } },
  './ChatActivity.tsx': { ChatStatusIndicator: 'Indicator', ProjectActivityBadge: 'Badge' },
});

test('a chat row is its title with what goes on in it on the right; the label says the same', () => {
  for (const status of ['idle', 'running', 'awaiting'] as const) {
    activity.chatActivity.set(7, status);
    let href = '';
    const row = sections.SessionRow({ session: { id: 7, title: 'Sohbet', brand: 'codex' }, avatar: null, active: true, onOpen: (value: string) => { href = value; } });
    assert.ok(flatten(row.props.style).minHeight >= 44);
    assert.equal(flatten(row.props.style).backgroundColor, theme.colors.sidebarActive);
    assert.equal(nodes(row).find((node) => node.type === 'Text')!.props.children, 'Sohbet');
    assert.equal(nodes(row).find((node) => node.type === 'Indicator')!.props.status, status);
    assert.equal(row.props.accessibilityLabel, status === 'idle' ? 'Sohbet' : `Sohbet, ${status === 'running' ? 'Çalışıyor' : 'Onay bekliyor'}`);
    row.props.onPress();
    assert.equal(href, '/sohbet/7?title=Sohbet');
  }
  activity.chatActivity.set(7, 'idle');
});

test('a chat row shows its bot and names it, or the provider of a chat without one', () => {
  const row = (avatar: object | null) => sections.SessionRow({ session: { id: 7, title: 'Sohbet', brand: 'codex' }, avatar, active: false, onOpen() {} });
  const bot = row({ kind: 'portrait', name: 'Coder', portrait: 'yazilimci' });
  assert.equal(bot.props.accessibilityLabel, 'Sohbet, Coder');
  assert.ok(nodes(bot).some((node) => node.type === 'AgentAvatar'));
  assert.equal(nodes(row(null)).find((node) => node.type === 'ProviderLogo')!.props.brand, 'codex');
});

test('an unread chat says so, but not the one on screen; holding a row opens its menu', () => {
  const session = { id: 8, title: 'Yeni yanıt', brand: 'codex' };
  const held: unknown[] = [];
  const row = (active: boolean) => sections.SessionRow({ session, avatar: null, active, onOpen() {}, onMenu: (chat: unknown) => held.push(chat) });
  assert.equal(row(false).props.accessibilityLabel, 'Yeni yanıt, Okunmamış yanıt');
  assert.equal(row(true).props.accessibilityLabel, 'Yeni yanıt');
  row(false).props.onLongPress({ nativeEvent: { pageY: 300 } });
  assert.deepEqual(held, [session]);
});

test('a project row counts all its chats once and includes the activity in its label', () => {
  activity.chatActivity.set(1, 'running');
  activity.chatActivity.set(2, 'awaiting');
  activity.chatActivity.set(99, 'running');
  let href = '';
  const row = sections.ProjectRow({ group: { project: { id: 4, name: 'Proje' }, sessions: [{ id: 1 }, { id: 2 }, { id: 2 }] }, active: false, onOpen: (value: string) => { href = value; } });
  assert.deepEqual(nodes(row).find((node) => node.type === 'Badge')!.props.counts, { working: 1, awaitingApproval: 1 });
  assert.equal(row.props.accessibilityLabel, 'Proje, 1 çalışıyor, 1 onay bekliyor');
  row.props.onPress();
  assert.equal(href, '/proje/4?name=Proje');
  for (const id of [1, 2, 99]) activity.chatActivity.set(id, 'idle');
});

function indicatorHarness(reduced: boolean) {
  const effects: Array<() => any> = [];
  const values: boolean[] = [];
  let changed!: (enabled: boolean) => void;
  let started = 0;
  let stopped = 0;
  let removed = false;
  const progress = { setValue() {}, interpolate: (value: any) => value };
  class Value { constructor() { return progress; } }
  const exports = renderModule('./components/sidebar/ChatActivity.tsx', {
    react: { useState: () => [reduced, (v: boolean) => values.push(v)], useRef: () => ({ current: progress }), useEffect: (effect: () => any) => effects.push(effect) },
    'react-native': { ...native, AccessibilityInfo: {
      isReduceMotionEnabled: async () => true,
      addEventListener(_event: string, listener: typeof changed) { changed = listener; return { remove() { removed = true; } }; },
    }, Animated: { View: 'AnimatedView', Value, timing: () => ({}), sequence: () => ({}), loop: () => ({ start() { started++; }, stop() { stopped++; } }) },
    Easing: { linear: 'linear', bezier: () => 'bezier' } },
    '../../../application/chat-activity.ts': activity, '../../font.ts': { font: {}, sans }, '../../theme.ts': theme,
  });
  return { ChatStatusIndicator: exports.ChatStatusIndicator, ProjectActivityBadge: exports.ProjectActivityBadge, effects, values, change: (v: boolean) => changed(v), stats: () => ({ started, stopped, removed }) };
}

test('indicator has desktop dimensions and labels; reduced motion keeps it still and subscribes to preference changes', async () => {
  for (const reduced of [true, false]) for (const status of ['idle', 'running', 'awaiting'] as const) {
    const h = indicatorHarness(reduced);
    const tree = h.ChatStatusIndicator({ status });
    if (status === 'idle') assert.equal(tree, null);
    else {
      assert.equal(tree.props.style.width, 12);
      assert.equal(tree.props.accessibilityLabel, status === 'running' ? 'Çalışıyor' : 'Onay bekliyor');
      if (status === 'awaiting') {
        const dot = flatten(tree.props.children.props.style);
        assert.equal(dot.width, 10);
        assert.equal(dot.backgroundColor, theme.colors.warning);
      }
    }
    const cleanupPreference = h.effects[0]!();
    h.change(false);
    await Promise.resolve();
    assert.deepEqual(h.values, [false]); // a late initial query must not overwrite an event
    const cleanupAnimation = h.effects[1]!();
    assert.equal(h.stats().started, !reduced && status !== 'idle' ? 1 : 0);
    cleanupAnimation?.();
    cleanupPreference();
    assert.equal(h.stats().removed, true);
    assert.equal(h.stats().stopped, h.stats().started);
  }
});

test('project badge is absent at zero and uses separate working and warning counters with the desktop description', () => {
  const h = indicatorHarness(true);
  assert.equal(h.ProjectActivityBadge({ counts: { working: 0, awaitingApproval: 0 } }), null);
  const tree = h.ProjectActivityBadge({ counts: { working: 2, awaitingApproval: 1 } });
  assert.equal(tree.props.accessibilityLabel, '2 çalışıyor, 1 onay bekliyor');
  const texts = nodes(tree).filter((node) => node.type === 'Text');
  assert.equal(texts[0]!.props.children, 2);
  assert.equal(texts[1]!.props.children, 1);
  assert.equal(flatten(texts[1]!.props.style).color, theme.colors.warning);
  assert.equal(flatten(texts[1]!.props.style).minWidth, 16);
});


const logoModule = renderModule('./components/ProviderLogo.tsx', {
  react: { useId: () => 'logo-instance' },
  'react-native': native, './Icon.tsx': { Icon: 'Icon' },
  'react-native-svg': Object.fromEntries(['default', 'Defs', 'FeBlend', 'FeFlood', 'FeGaussianBlur', 'Filter', 'G', 'Mask', 'Path'].map((name) => [name, name])),
  '../../application/provider-brand.ts': providerBrand, '../theme.ts': theme,
});

// H3.1d-2: the api brands have no mark drawn on the phone; they keep the neutral glyph but say their own name.
test('api brands without a drawn mark show the neutral glyph with their own name', () => {
  for (const [brand, label] of [['deepseek', 'DeepSeek'], ['moonshot', 'Kimi (Moonshot)'], ['lmstudio', 'LM Studio'], ['openai-compat', 'Özel (OpenAI uyumlu)']]) {
    for (const size of [16, 36]) {
      const tree = logoModule.ProviderLogo({ brand, size });
      assert.equal(tree.props.accessibilityLabel, label);
      assert.equal(tree.props.children.type, 'Icon');
      assert.equal(tree.props.children.props.name, 'MessageSquare');
      assert.equal(tree.props.children.props.size, size === 16 ? 14 : Math.round(size * 0.5));
    }
  }
});

test('provider slot uses desktop dimensions, accessible labels, fallback and large plate', () => {
  for (const brand of ['claude', 'codex', 'ollama', 'copilot', 'cursor', 'openrouter', 'grok', 'antigravity', 'unknown', null]) {
    for (const size of [16, 32, 36]) {
      const tree = logoModule.ProviderLogo({ brand, size });
      const style = flatten(tree.props.style);
      assert.equal(tree.props.testID, 'chat-brand-slot');
      assert.equal(tree.props.accessibilityRole, 'image');
      assert.equal(tree.props.accessibilityLabel, providerBrand.chatBrandLabel(brand) ?? 'Sağlayıcı bilgisi yok');
      assert.equal(style.width, size);
      assert.equal(style.height, size);
      assert.equal(style.flexShrink, 0);
      const mark = tree.props.children;
      const known = providerBrand.providerBrand(brand);
      assert.equal(mark.props.size, size === 16 ? 14 : Math.round(size * (known ? 0.55 : 0.5)));
      if (known) {
        const svg = mark.type(mark.props);
        assert.equal(svg.props.viewBox, '0 0 24 24');
        assert.equal(svg.props.width, mark.props.size);
        assert.equal(svg.props.fill, 'none');
      } else {
        assert.equal(mark.type, 'Icon');
        assert.equal(mark.props.name, 'MessageSquare');
        assert.equal(mark.props.color, theme.colors.mutedForeground);
      }
      assert.equal(style.borderWidth, size > 16 ? 1 : undefined);
      if (size > 16) {
        assert.equal(style.backgroundColor, theme.colors.surface);
        assert.equal(style.borderColor, theme.colors.border);
      }
    }
  }
});

// Compare the actual SVG element trees, including every path and filter primitive.
const desktopLogos = renderModule('../../../dashboard-v2/src/components/app/icons.tsx', { '@/components/icons': { icon: (_name: string, Draw: any) => Draw }, '@/components/icons/openai': new Proxy({}, { get: () => () => null }) });
function normalizedSvg(node: any, color: string): any {
  if (node == null || typeof node !== 'object') return node;
  if (Array.isArray(node)) return Array.from(node, (child) => normalizedSvg(child, color));
  if (node.type === undefined) return normalizedSvg(node.props.children, color);
  const props = Object.fromEntries(Object.entries(node.props).flatMap(([key, value]) => {
    if (key === 'children' || key === 'aria-hidden' || key === 'colorInterpolationFilters') return [];
    if (typeof value === 'string') value = value.replaceAll('logo-instance-', '').replaceAll('currentColor', color);
    return [[key, value]];
  }));
  const type = node.type === 'default' ? 'svg' : typeof node.type === 'string' ? node.type[0].toLowerCase() + node.type.slice(1) : node.type;
  return { type, props, children: normalizedSvg(node.props.children, color) };
}

test('all eight native SVGs retain desktop paths, viewBox, colors, masks and filters', () => {
  const names = { claude: 'Claude', codex: 'CodexBrand', ollama: 'Ollama', copilot: 'GitHubCopilot', cursor: 'Cursor', openrouter: 'OpenRouter', grok: 'Grok', antigravity: 'Antigravity' };
  for (const [brand, name] of Object.entries(names)) {
    const mark = logoModule.ProviderLogo({ brand }).props.children;
    const mobile = mark.type(mark.props);
    const desktop = desktopLogos[`${name}LogoIcon`]({ size: 14 });
    assert.deepEqual(normalizedSvg(mobile, theme.colors.foreground),
      normalizedSvg(desktop, brand === 'openrouter' ? theme.colors.brandOpenrouter : theme.colors.foreground), brand);
  }
});


function sidebarHarness(loose: object[] = []) {
  const state: any[] = [];
  let cursor = 0;
  const { Sidebar } = renderModule('./components/sidebar/Sidebar.tsx', {
    react: { useEffect() {}, useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot(), useState: (initial: any) => { const index = cursor++; if (!(index in state)) state[index] = initial; return [state[index], (value: any) => { state[index] = value; }]; } },
    'react-native': { ...native, ScrollView: 'ScrollView' },
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ top: 50, bottom: 34 }) },
    '../Icon.tsx': { Icon: 'Icon' }, '../Floating.tsx': { FloatingButtons: 'FloatingButtons' }, '../Motion.tsx': { Press: 'Press', lift: {} }, '../PopMenu.tsx': { PopMenu: 'PopMenu' }, '../../drawer-context.ts': { useDrawer: () => ({ isOpen: true }) }, '../../../application/chat-activity.ts': activity,
    '../Section.tsx': { Section: 'Section' }, '../Segments.tsx': { Segments: 'Segments' },
    '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': navigation, '../../sidebar-model.ts': sidebarModel, '../../agent-avatar-model.ts': { chatRowAvatar: () => null }, './SidebarSections.tsx': { SessionRow: 'SessionRow', ProjectRow: 'ProjectRow' },
  });
  const went: string[] = [];
  const props: Record<string, any> = { pathname: '/', groups: { projects: [{ project: { id: 4, name: 'Proje' }, sessions: [] }], loose }, status: 'ready', onClose() {}, onNavigate: (href: string) => went.push(href), onRetry() {}, onCreateProject() {}, onChatMenu() {}, onRename() {}, onMarkUnread() {}, onArchive: async () => [], onDelete: async () => [] };
  return { props, went, render: () => { cursor = 0; return nodes(Sidebar(props)); } };
}
const pressOf = (all: Element[], label: string) => all.find((node) => (node.props.label ?? node.props.accessibilityLabel) === label)!;

test('the menu leads to settings, search, a new chat and the other pages; its button stands where the opening one does', () => {
  const h = sidebarHarness();
  let closed = 0;
  h.props.onClose = () => { closed += 1; };
  const all = h.render();
  for (const label of ['Ayarlar', 'Ara', 'Yeni sohbet', 'Odalar', 'Notlar', 'Bellek']) pressOf(all, label).props.onPress();
  assert.deepEqual(h.went, ['/ayarlar', '/sohbetler?ara=1', '/', '/odalar', '/notlar', '/bellek']);
  const [close] = all.find((node) => node.type === 'FloatingButtons')!.props.actions;
  assert.equal(close.label, 'Kenar çubuğunu kapat');
  close.onPress();
  assert.equal(closed, 1);
  assert.equal(all.find((node) => node.type === 'Section')!.props.action.label, 'Yeni proje');
});

test('a long list shows its first chats, and more at a touch', () => {
  const h = sidebarHarness(Array.from({ length: 60 }, (_, id) => ({ id: id + 1, title: `S${id}`, createdAt: '2026-01-01T00:00:00Z' })));
  const count = () => h.render().filter((node) => node.type === 'SessionRow').length;
  const first = count();
  assert.ok(first > 0 && first < 60);
  const more = () => h.render().find((node) => typeof node.type === 'function' && node.props.label === 'Daha fazla göster');
  more()!.props.onPress();
  assert.ok(count() > first);
  while (more()) more()!.props.onPress();
  assert.equal(count(), 60);
});

test('several chats are chosen and deleted inside the menu; one at work stays out, one that could not go stays chosen', async () => {
  const h = sidebarHarness([1, 2, 3, 4].map((id) => ({ id, title: `S${id}`, createdAt: '2026-01-01T00:00:00Z' })));
  activity.chatActivity.set(4, 'running');
  const rows = () => h.render().filter((node) => node.type === 'SessionRow');
  const says = (text: string) => h.render().some((node) => node.type === 'Text' && node.props.children === text);
  const item = (label: string) => h.render().find((node) => node.type === 'PopMenu')!.props.items.find((entry: { label: string }) => entry.label === label);
  assert.equal(rows()[0]!.props.picked, undefined);
  let pick!: () => void;
  h.props.onChatMenu = (_chat: unknown, _y: number, start: () => void) => { pick = start; };
  rows()[1]!.props.onMenu({ id: 2 }, 300);
  pick();
  assert.deepEqual(rows().map((row) => row.props.picked), [false, true, false, false]);
  assert.ok(says('1 seçili'));
  assert.equal(pressOf(h.render(), 'Ayarlar'), undefined, 'the bar gives way to the bin');
  assert.equal(item('Yeniden adlandır').disabled, false);
  item('Tümünü seç').onPress();
  assert.deepEqual(rows().map((row) => row.props.picked), [true, true, true, false]);
  assert.equal(item('Yeniden adlandır').disabled, true);
  rows()[0]!.props.onPick(1);
  let asked: number[] = [];
  h.props.onDelete = async (ids: number[]) => { asked = ids; return null; };
  pressOf(h.render(), '2 sohbeti sil').props.onPress();
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(asked, [2, 3]);
  assert.ok(says('2 seçili'), 'a changed mind keeps the choice');
  h.props.onDelete = async () => [3];
  pressOf(h.render(), '2 sohbeti sil').props.onPress();
  await new Promise((resolve) => setImmediate(resolve));
  assert.deepEqual(rows().map((row) => row.props.picked), [false, false, true, false]);
  pressOf(h.render(), 'Seçimi bitir').props.onPress();
  assert.ok(pressOf(h.render(), 'Ayarlar'));
  activity.chatActivity.set(4, 'idle');
});

test('nothing to show is said once it is known, and a failed load can be tried again', () => {
  const h = sidebarHarness();
  const says = (text: string) => h.render().some((node) => node.type === 'Text' && node.props.children === text);
  assert.ok(says('Henüz sohbet yok'));
  h.props.status = 'loading';
  assert.ok(!says('Henüz sohbet yok'));
  h.props.status = 'error';
  let tried = 0;
  h.props.onRetry = () => { tried += 1; };
  assert.ok(says('Bağlanılamadı'));
  pressOf(h.render(), 'Tekrar dene').props.onPress();
  assert.equal(tried, 1);
});

test('the place switch is there only with a paired computer; one that is away is said, and a tap tries again', () => {
  const h = sidebarHarness();
  assert.ok(!h.render().some((node) => node.type === 'Segments'));
  let tried = 0;
  Object.assign(h.props, { onRetry: () => { tried += 1; }, places: { active: 'mac', computerName: 'Mac', computerAway: true, onChange() {} } });
  const all = h.render();
  const shown = all.find((node) => node.type === 'Segments')!;
  assert.equal(shown.props.value, 'mac');
  assert.equal(shown.props.options[1].label, 'Mac');
  pressOf(all, 'Tekrar dene').props.onPress();
  assert.equal(tried, 1);
});

test('AppDrawer is as wide as the window and tracks size changes', () => {
  for (const width of [390, 844]) {
    const { AppDrawer } = renderModule('./components/AppDrawer.tsx', {
      react: { useCallback: (fn: unknown) => fn, useEffect() {}, useMemo: (fn: () => unknown) => fn(), useRef: () => ({ current: null }), useState: (initial: unknown) => [initial, () => {}] },
      'react-native': { BackHandler: {}, Keyboard: { dismiss() {} }, useWindowDimensions: () => ({ width, height: 800 }) },
      'react-native-gesture-handler/DrawerLayout': { default: 'DrawerLayout' },
      '../drawer-context.ts': { DrawerContext: { Provider: 'Provider' } },
      '../theme.ts': theme,
    });
    const drawer = nodes(AppDrawer({ children: null, renderSidebar: () => null })).find((node) => node.type === 'DrawerLayout')!;
    assert.equal(drawer.props.drawerWidth, width);
    assert.equal(drawer.props.drawerPosition, 'left');
    assert.ok(drawer.props.edgeWidth > 0);
  }
});

const chatRows = renderModule('./components/ChatListRow.tsx', {
  react: { useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot() }, 'react-native': native,
  '../../application/chat-activity.ts': activity, '../chat-list-row-model.ts': chatListModel,
  '../font.ts': { font: {}, sans }, '../theme.ts': theme, './Motion.tsx': { tick() {} }, './SheetRow.tsx': { SheetRow: 'SheetRow' },
  './sidebar/ChatActivity.tsx': { ChatStatusIndicator: 'Indicator' },
});

test('a listed chat shows its last words and their time; what runs in it takes the place of the time', () => {
  const now = new Date('2026-10-31T12:00:00Z');
  const opened: number[] = [];
  const draw = () => chatRows.ChatListRow({ session: { id: 7, title: 'Sohbet', createdAt: '2026-10-31T10:00:00Z' }, now, preview: 'Son söz', onOpen: (id: number) => opened.push(id) });
  activity.chatActivity.set(7, 'idle');
  const row = draw();
  assert.equal(row.props.label, 'Sohbet');
  assert.equal(row.props.detail, 'Son söz');
  assert.ok(nodes(row.props.trailing).some((node) => node.props.children === '2s'));
  row.props.onPress();
  assert.deepEqual(opened, [7]);
  activity.chatActivity.set(7, 'running');
  assert.equal(draw().props.trailing.type, 'Indicator');
  activity.chatActivity.set(7, 'idle');
});

test('chat row relative time matches desktop boundaries, future dates and invalid timestamps', () => {
  const now = new Date('2026-10-31T12:00:00Z');
  for (const [difference, expected] of [[-1, 'şimdi'], [0, 'şimdi'], [59_999, 'şimdi'], [60_000, '1dk'], [3_599_999, '59dk'], [3_600_000, '1s'], [86_399_999, '23s'], [86_400_000, '1g'], [172_800_000, '2g']] as const) {
    const at = new Date(now.getTime() - difference);
    assert.equal(chatListModel.formatRelativeTime(at, now), expected);
    assert.equal(chatListModel.formatRelativeTime(at.toISOString(), now), expected);
  }
  assert.equal(chatListModel.formatRelativeTime('invalid', now), 'şimdi');
});

test('the project page lists its chats with their last words; editing and deleting stand in its menu', () => {
  const session = { id: 8, title: 'Test sohbeti', brand: 'claude', createdAt: '2026-10-31T10:00:00Z', lastMessagePreview: 'Önizleme' };
  const routes: string[] = [];
  const mocks: Record<string, unknown> = {
    react: { useState: (initial: unknown) => [initial, () => {}] },
    'react-native': { ...native, ScrollView: 'ScrollView' }, './Icon.tsx': { Icon: 'Icon' },
    'expo-router': { useRouter: () => ({ push: (href: string) => routes.push(href) }) },
    '../font.ts': { font: {}, sans }, '../theme.ts': theme, '../navigation.ts': { icons: {} },
    '../sidebar-context.ts': { useSidebarActions: () => ({}) }, '../container.ts': { container: {} },
    '../hooks/use-project-detail.ts': { useProjectDetail: () => ({ status: 'ready', project: { id: 4, name: 'Proje', instructions: '' }, sessions: [session] }) },
    './SheetRow.tsx': { SheetRow: 'SheetRow', SheetGroup: 'SheetGroup' }, './Motion.tsx': { lift: {}, Press: 'Press' }, './LoadState.tsx': { LoadFailed: 'LoadFailed' },
    '../../domain/places.ts': places,
  };
  for (const name of ['BottomSheet', 'Button', 'ProjectSourcesSection', 'ProjectFormSheet', 'Screen', 'ScreenHeader', 'Section', 'ChatListRow']) mocks[`./${name}.tsx`] = { [name]: name };
  const { ProjectView } = renderModule('./components/ProjectView.tsx', mocks);
  const all = nodes(ProjectView({ config: {}, projectId: 4, title: 'Proje' }));
  const row = all.find((node) => node.type === 'ChatListRow')!;
  assert.equal(row.props.preview, session.lastMessagePreview);
  row.props.onOpen(session.id);
  all.find((node) => node.type === 'Press')!.props.onPress();
  assert.deepEqual(routes, [`/sohbet/8?title=${encodeURIComponent(session.title)}`, '/?project=4&name=Proje']);
  assert.deepEqual(all.filter((node) => node.type === 'SheetRow').map((node) => node.props.label), ['Projeyi düzenle', 'Projeyi sil']);
});
