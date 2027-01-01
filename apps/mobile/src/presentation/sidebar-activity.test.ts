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
let activitySubscriptions = 0;
const sections = renderModule('./components/sidebar/SidebarSections.tsx', {
  react: { useState: () => [{}, () => {}], useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => { activitySubscriptions++; return snapshot(); } },
  'react-native': native, '../Icon.tsx': { Icon: 'Icon' },
  '../../../application/chat-activity.ts': activity, '../../../domain/places.ts': places,
  '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': { icons: { expanded: 'ChevronDown', collapsed: 'ChevronRight' } },
  '../../sidebar-model.ts': { snippetParts: () => null }, '../IconButton.tsx': { IconButton: 'IconButton' },
  '../ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' },
  '../../agent-avatar-model.ts': { chatRowAvatar: () => null }, '../AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' },
  './ChatActivity.tsx': { ChatStatusIndicator: 'Indicator', ProjectActivityBadge: 'Badge' },
});

test('SessionRow always reserves the same 12px slot and 4px gap, with accessible status and navigation', () => {
  const { SessionRow } = sections;
  for (const status of ['idle', 'running', 'awaiting'] as const) {
    activity.chatActivity.set(7, status);
    let href = '';
    const row = SessionRow({ session: { id: 7, title: 'Sohbet', brand: 'codex' }, active: true, onOpen: (value: string) => { href = value; } });
    assert.equal(flatten(row.props.style).gap, 4);
    const slot = row.props.children[0];
    assert.equal(slot.props.testID, 'chat-status-slot');
    assert.equal(flatten(slot.props.style).width, 12);
    assert.equal(flatten(slot.props.style).height, 12);
    assert.equal(flatten(slot.props.style).flexShrink, 0);
    assert.equal(slot.props.children.props.status, status);
    assert.equal(row.props.children[1].type, 'ProviderLogo');
    assert.equal(row.props.children[1].props.brand, 'codex');
    assert.equal(row.props.children[2].type, 'Text');
    assert.equal(row.props.children[2].props.children, 'Sohbet');
    assert.equal(row.props.accessibilityLabel, status === 'idle' ? 'Sohbet' : `Sohbet, ${status === 'running' ? 'Çalışıyor' : 'Onay bekliyor'}`);
    row.props.onPress();
    assert.equal(href, '/sohbet/7?title=Sohbet');
  }
  activity.chatActivity.set(7, 'idle');
});

test('a chat on the computer is marked and says so; one on the server is not', () => {
  const row = (id: number) => sections.SessionRow({ session: { id, title: 'Sohbet' }, active: false, onOpen() {} });
  const marks = (root: any) => nodes(root).filter((node) => typeof node.type === 'function').map((node) => node.type(node.props)?.type);
  const far = row(places.appChatId('mac', 7));
  assert.equal(far.props.accessibilityLabel, 'Sohbet, Bilgisayarda');
  assert.ok(marks(far).includes('Icon'));
  assert.ok(!marks(row(7)).includes('Icon'));
});

test('collapsed project counts all its chats once and includes the activity in its button label', () => {
  activity.chatActivity.set(1, 'running');
  activity.chatActivity.set(2, 'awaiting');
  activity.chatActivity.set(99, 'running');
  const tree = sections.ProjectsSection({ projects: [{ project: { id: 4, name: 'Proje' }, sessions: [{ id: 1 }, { id: 2 }, { id: 2 }] }], pathname: '/', onOpen() {}, onCreate() {} });
  const badge = nodes(tree).find((node) => node.type === 'Badge')!;
  assert.deepEqual(badge.props.counts, { working: 1, awaitingApproval: 1 });
  assert.ok(nodes(tree).some((node) => node.props.accessibilityLabel === 'Proje, 1 çalışıyor, 1 onay bekliyor'));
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
        assert.equal(dot.width, 7);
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


function sidebarHarness() {
  const state: any[] = [];
  let cursor = 0;
  // The real hook reads/writes AsyncStorage through the container; here it is a state-backed stand-in that records saves.
  const saved: boolean[] = [];
  const navigation = { drawerItems: [{ name: 'home', href: '/', title: 'Ana Sayfa', icon: 'home' }], icons: { closeSidebar: 'sidebar' }, newChatItem: { title: 'Yeni sohbet', href: '/sohbet/yeni' }, settingsItem: { title: 'Ayarlar', href: '/ayarlar' } };
  const { Sidebar } = renderModule('./components/sidebar/Sidebar.tsx', {
    react: { useMemo: (compute: () => unknown) => compute(), useState: (initial: any) => {
      const index = cursor++;
      if (!(index in state)) state[index] = initial;
      return [state[index], (value: any) => { state[index] = typeof value === 'function' ? value(state[index]) : value; }];
    } },
    'react-native': { ...native, ScrollView: 'ScrollView', TextInput: 'TextInput' },
    'react-native-safe-area-context': { SafeAreaView: 'SafeAreaView', useSafeAreaInsets: () => ({ bottom: 0 }) },
    '../Icon.tsx': { Icon: 'Icon' },
    '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': navigation,
    '../../sidebar-model.ts': sidebarModel, '../IconButton.tsx': { IconButton: 'IconButton' },
    '../../hooks/use-conversations-collapse.ts': { useConversationsCollapse: () => {
      const index = cursor++;
      if (!(index in state)) state[index] = true;
      return { expanded: state[index], toggle: () => { saved.push(state[index]); state[index] = !state[index]; } };
    } },
    '../../hooks/use-chat-search.ts': { useChatSearch: () => ({ status: 'ready', hits: [] }) },
    '../../hooks/use-vault-search.ts': { useVaultSearch: () => ({ status: 'unavailable' }) },
    './SidebarSections.tsx': sections, '../Segments.tsx': { Segments: 'Segments' },
  });
  const props = { pathname: '/', groups: { projects: [{ project: { id: 4, name: 'Proje' }, sessions: [] }], loose: [] }, status: 'ready', onClose() {}, onNavigate() {}, onRetry() {}, onCreateProject() {}, onSearch: async () => [], onVaultSearch: async () => null };
  const render = () => { cursor = 0; return Sidebar(props); };
  return { render, props, saved };
}

test('only section headings pin as direct scroll children; project creation stays accessible and bodies keep rows', () => {
  const h = sidebarHarness();
  let created = 0;
  h.props.onCreateProject = () => { created++; };
  const scroll = nodes(h.render()).find((node) => node.type === 'ScrollView')!;
  const children = scroll.props.children;
  assert.deepEqual(Array.from(scroll.props.stickyHeaderIndices), [2, 5]);
  assert.equal(children[2].type, sections.ProjectsHeading);
  assert.equal(children[5].type, sections.ConversationsHeading);
  assert.equal(children[5].props.expanded, true);
  assert.equal(children[0].type, 'View');
  assert.equal(flatten(children[0].props.children[0].props.style).height >= 40, true);
  for (const index of scroll.props.stickyHeaderIndices) {
    const header = children[index].type(children[index].props);
    assert.equal(flatten(header.props.style).backgroundColor, theme.colors.sidebar);
  }
  const projectHeading = children[2].type(children[2].props);
  const create = nodes(projectHeading).find((node) => node.props.label === 'Yeni proje')!;
  assert.ok(create.props.size >= 40);
  create.props.onPress();
  assert.equal(created, 1);
  for (const index of [3, 6]) {
    assert.equal(children[index].props.showHeading, false);
    const body = children[index].type(children[index].props);
    assert.equal(flatten(body.props.style)?.marginTop, undefined);
    assert.ok(!nodes(body).some((node) => node.type === sections.SectionHeading || node.type === sections.ProjectsHeading));
  }
  const projectBody = children[3].type(children[3].props);
  assert.ok(nodes(projectBody).some((node) => node.props.accessibilityLabel === 'Proje'));
});

test('the place switch is there only with a paired computer; one that is away is said, and a tap tries again', () => {
  const h = sidebarHarness();
  assert.ok(!nodes(h.render()).some((node) => node.type === 'Segments'));
  let tried = 0;
  Object.assign(h.props, { onRetry: () => { tried++; }, places: { active: 'mac', computerName: 'Mac', computerAway: true, onChange() {} } });
  const all = nodes(h.render());
  const places = all.find((node) => node.type === 'Segments')!;
  assert.equal(places.props.value, 'mac');
  assert.equal(places.props.options[1].label, 'Mac');
  all.find((node) => nodes(node.props.children).some((child) => child.props?.name === 'CloudOff') && node.type === 'TouchableOpacity')!.props.onPress();
  assert.equal(tried, 1);
});

test('top row starts with a 40px close button (desktop "Kenar çubuğunu kapat") before the search, and it calls onClose', () => {
  const h = sidebarHarness();
  let closed = 0;
  h.props.onClose = () => { closed++; };
  const tree = h.render();
  const topRow = nodes(tree).find((node) => Array.isArray(node.props.children) && node.props.children.some((child: any) => child?.type === 'IconButton'))!;
  const [close, search] = topRow.props.children as Element[];
  assert.equal(close!.type, 'IconButton');
  assert.equal(close!.props.label, 'Kenar çubuğunu kapat');
  assert.equal(close!.props.icon, 'sidebar');
  assert.equal(close!.props.size ?? 40, 40); // IconButton default is 40
  assert.ok(flatten(search!.props.style).flex === 1 && nodes(search).some((node) => node.type === 'TextInput'));
  close!.props.onPress();
  assert.equal(closed, 1);
});

test('AppDrawer is as wide as the window and tracks size changes', () => {
  for (const width of [390, 844]) {
    const { AppDrawer } = renderModule('./components/AppDrawer.tsx', {
      react: { useCallback: (fn: unknown) => fn, useEffect() {}, useMemo: (fn: () => unknown) => fn(), useRef: () => ({ current: null }), useState: (initial: unknown) => [initial, () => {}] },
      'react-native': { BackHandler: {}, useWindowDimensions: () => ({ width, height: 800 }) },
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

test('search disables pinning with or without projects; clearing it restores the normal headings', () => {
  const h = sidebarHarness();
  const input = () => nodes(h.render()).find((node) => node.type === 'TextInput')!;
  for (const query of ['Proje', 'eşleşmeyen']) {
    input().props.onChangeText(query);
    const tree = h.render();
    const scroll = nodes(tree).find((node) => node.type === 'ScrollView')!;
    assert.equal(scroll.props.stickyHeaderIndices.length, 0);
    assert.ok(!nodes(scroll).some((node) => node.type === sections.ProjectsHeading || node.type === sections.ConversationsSection));
    assert.equal(nodes(scroll).filter((node) => node.type === sections.ProjectsSection).length, query === 'Proje' ? 1 : 0);
    assert.ok(nodes(scroll).some((node) => node.type === sections.SearchResultsSection));
    assert.ok(nodes(scroll).some((node) => node.type === sections.VaultResultsSection));
    nodes(tree).find((node) => node.props.accessibilityLabel === 'Aramayı temizle')!.props.onPress();
    const normal = nodes(h.render()).find((node) => node.type === 'ScrollView')!;
    assert.deepEqual(Array.from(normal.props.stickyHeaderIndices), [2, 5]);
  }
  input().props.onChangeText('   ');
  assert.deepEqual(Array.from(nodes(h.render()).find((node) => node.type === 'ScrollView')!.props.stickyHeaderIndices), [2, 5]);
});


test('conversations heading only toggles, without activity counts or subscriptions, and matches desktop typography', () => {
  activity.chatActivity.set(1, 'running');
  activity.chatActivity.set(2, 'awaiting');
  const subscriptionsBefore = activitySubscriptions;
  let toggled = 0;
  try {
    for (const expanded of [true, false]) {
      const tree = sections.ConversationsHeading({ expanded, onToggle() { toggled++; } });
      assert.equal(tree.props.accessibilityRole, 'button');
      assert.equal(tree.props.accessibilityLabel, 'Sohbetler');
      assert.equal(tree.props.accessibilityHint, undefined);
      assert.equal(tree.props.accessibilityState.expanded, expanded);
      assert.ok(flatten(tree.props.style).minHeight >= 40);
      assert.equal(flatten(tree.props.style).gap, 4);
      const texts = nodes(tree).filter((node) => node.type === 'Text');
      assert.equal(texts.length, 1);
      assert.equal(texts[0]!.props.children, 'Sohbetler');
      const titleStyle = flatten(texts[0]!.props.style);
      assert.equal(titleStyle.fontSize, 12);
      assert.equal(titleStyle.lineHeight, 16);
      assert.equal(titleStyle.fontFamily, 'Inter_500Medium');
      assert.equal(titleStyle.fontWeight, undefined);
      assert.equal(titleStyle.color, theme.colors.sidebarHeading);
      const chevron = nodes(tree).find((node) => node.type === 'Icon')!;
      assert.equal(chevron.props.name, expanded ? 'ChevronDown' : 'ChevronRight');
      assert.equal(chevron.props.size, 12);
      assert.equal(chevron.props.color, titleStyle.color);
      tree.props.onPress();
    }
    assert.equal(toggled, 2);
    assert.equal(activitySubscriptions, subscriptionsBefore);
  } finally {
    for (const id of [1, 2]) activity.chatActivity.set(id, 'idle');
  }
});

test('collapsing conversations hides rows, errors and empty state; expansion restores retry and navigation', () => {
  let retried = 0;
  const props = { loose: [{ id: 7, title: 'Sohbet' }], pathname: '/sohbet/7', onOpen() {}, onRetry() { retried++; }, showHeading: false };
  for (const status of ['loading', 'error', 'ready']) {
    for (const loose of [props.loose, []]) {
      const body = sections.ConversationsSection({ ...props, loose, status, expanded: false });
      assert.equal(nodes(body).length, 1);
    }
  }
  const error = sections.ConversationsSection({ ...props, status: 'error', expanded: true });
  nodes(error).find((node) => node.props.label === 'Tekrar dene')!.props.onPress();
  assert.equal(retried, 1);
  const ready = sections.ConversationsSection({ ...props, status: 'ready', expanded: true });
  const row = nodes(ready).find((node) => node.type === sections.SessionRow)!;
  assert.equal(row.props.session.id, 7);
  assert.equal(row.props.active, true);
  const empty = sections.ConversationsSection({ ...props, loose: [], status: 'ready', expanded: true });
  assert.ok(nodes(empty).some((node) => node.props.children === 'Henüz sohbet yok'));
});

test('sticky conversations heading toggles its body and keeps the preference through search', () => {
  const h = sidebarHarness();
  const children = () => nodes(h.render()).find((node) => node.type === 'ScrollView')!.props.children;
  const heading = () => { const node = children()[5]; return node.type(node.props); };
  assert.equal(children()[6].props.expanded, true);
  heading().props.onPress();
  assert.equal(children()[6].props.expanded, false);
  assert.equal(heading().props.accessibilityState.expanded, false);
  nodes(h.render()).find((node) => node.type === 'TextInput')!.props.onChangeText('Sohbet');
  assert.ok(nodes(h.render()).some((node) => node.type === sections.SearchResultsSection));
  nodes(h.render()).find((node) => node.props.accessibilityLabel === 'Aramayı temizle')!.props.onPress();
  assert.equal(children()[6].props.expanded, false);
  heading().props.onPress();
  assert.equal(children()[6].props.expanded, true);
  // Each toggle goes through the persisting hook (the value it passes is the one before the toggle).
  assert.deepEqual(h.saved, [true, false]);
});

const chatRows = renderModule('./components/ChatListRow.tsx', {
  react: { useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot() },
  'react-native': native, '../../application/chat-activity.ts': activity,
  '../../application/provider-brand.ts': providerBrand,
  '../chat-list-row-model.ts': chatListModel, '../font.ts': { font: {}, sans }, '../theme.ts': theme,
  '../agent-avatar-model.ts': { chatRowAvatar: () => null }, './AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' },
  './ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' },
  './sidebar/ChatActivity.tsx': { ChatStatusIndicator: 'Indicator' },
});

test('large chat rows preserve status slots, desktop typography, metadata, preview and navigation', () => {
  const session = { id: 42, title: 'Proje sohbeti', brand: 'codex', agentId: 'registered', createdAt: '2026-10-31T10:00:00Z' };
  const now = new Date('2026-10-31T11:00:00Z');
  for (const status of ['idle', 'running', 'awaiting'] as const) {
    for (const active of [false, true]) {
      activity.chatActivity.set(42, status);
      let opened = 0;
      const row = chatRows.ChatListRow({ session, now, active, preview: 'Son mesaj', onOpen: (id: number) => { opened = id; } });
      const style = flatten(row.props.style);
      assert.equal(style.minHeight, 56);
      assert.equal(style.gap, 14);
      assert.equal(style.paddingHorizontal, 12);
      assert.equal(style.paddingVertical, 8);
      assert.equal(style.backgroundColor, active ? theme.colors.surface : undefined);
      assert.equal(row.props.accessibilityState.selected, active);
      assert.equal(row.props.accessibilityLabel, status === 'idle' ? session.title : `${session.title}, ${status === 'running' ? 'Çalışıyor' : 'Onay bekliyor'}`);
      const slot = nodes(row).find((node) => node.props.testID === 'chat-status-slot')!;
      assert.equal(flatten(slot.props.style).width, 12);
      assert.equal(flatten(slot.props.style).height, 12);
      assert.equal(slot.props.children.props.status, status);
      assert.equal(flatten(row.props.children[0].props.style).gap, 4);
      const logo = nodes(row).find((node) => node.type === 'ProviderLogo')!;
      assert.equal(logo.props.size, 36);
      assert.equal(logo.props.brand, 'codex');
      const texts = nodes(row).filter((node) => node.type === 'Text');
      assert.deepEqual(texts.map((node) => node.props.children), ['Proje sohbeti', 'Codex · 1s', 'Son mesaj']);
      for (const [index, size, height, color] of [[0, 15, 20, theme.colors.foreground], [1, 12, 16, theme.colors.textDim], [2, 12, 16, theme.colors.mutedForeground]] as const) {
        assert.equal(texts[index]!.props.numberOfLines, 1);
        assert.equal(flatten(texts[index]!.props.style).fontSize, size);
        assert.equal(flatten(texts[index]!.props.style).lineHeight, height);
        assert.equal(flatten(texts[index]!.props.style).color, color);
      }
      row.props.onPress();
      assert.equal(opened, 42);
    }
  }
  activity.chatActivity.set(42, 'idle');
  for (const preview of [undefined, null, '']) {
    const row = chatRows.ChatListRow({ session: { ...session, brand: 'unknown' }, now, preview, onOpen() {} });
    assert.deepEqual(nodes(row).filter((node) => node.type === 'Text').map((node) => node.props.children), [session.title, '1s']);
  }
  const registered = chatRows.ChatListRow({ session, now, agents: [{ id: 'registered', name: 'Ajan' }], onOpen() {} });
  assert.ok(nodes(registered).some((node) => node.props.children === 'Ajan · 1s'));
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

test('project chat list uses shared rows with server previews and preserves chat navigation', () => {
  const session = { id: 8, title: 'Test sohbeti', brand: 'claude', createdAt: '2026-10-31T10:00:00Z', lastMessagePreview: 'Önizleme' };
  const agents = [{ id: 'a1', name: 'Ajan' }];
  const routes: string[] = [];
  const mocks: Record<string, unknown> = {
    react: { useState: (initial: unknown) => [initial, () => {}] },
    'react-native': { ...native, ScrollView: 'ScrollView' }, './Icon.tsx': { Icon: 'Icon' },
    'expo-router': { useRouter: () => ({ push: (href: string) => routes.push(href) }) },
    '../font.ts': { font: {}, sans }, '../theme.ts': theme, '../navigation.ts': { icons: {} },
    '../sidebar-context.ts': { useSidebarActions: () => ({}) }, '../container.ts': { container: {} },
    '../hooks/use-project-detail.ts': { useProjectDetail: () => ({ status: 'ready', project: { id: 4, name: 'Proje', instructions: '' }, sessions: [session] }) },
    '../hooks/use-agents.ts': { useAgents: () => ({ agents }) },
    '../agent-avatar-model.ts': { avatarFor: () => ({ kind: 'initial', name: 'Ajan' }) },
  };
  for (const name of ['BottomSheet', 'Button', 'EmptyState', 'IconButton', 'ProjectSourcesSection', 'ProjectFormSheet', 'Screen', 'ScreenHeader', 'SheetRow', 'ChatListRow']) {
    mocks[`./${name}.tsx`] = { [name]: name };
  }
  mocks['../../domain/places.ts'] = places;
  const { ProjectView } = renderModule('./components/ProjectView.tsx', mocks);
  const tree = ProjectView({ config: {}, projectId: 4, title: 'Proje' });
  const row = nodes(tree).find((node) => node.type === 'ChatListRow')!;
  assert.deepEqual({ ...row.props.session }, { ...session });
  assert.equal(row.props.preview, session.lastMessagePreview);
  assert.equal(row.props.agents, agents);
  assert.equal(flatten(nodes(tree).find((node) => node.props.children?.includes?.(row))!.props.style).gap, 4);
  row.props.onOpen(session.id);
  assert.deepEqual(routes, [`/sohbet/8?title=${encodeURIComponent(session.title)}`]);
  const sheetRows = nodes(tree).filter((node) => node.type === 'SheetRow');
  assert.equal(sheetRows.length, 1);
  assert.equal(sheetRows[0]!.props.label, 'Yeni sohbet');
});
