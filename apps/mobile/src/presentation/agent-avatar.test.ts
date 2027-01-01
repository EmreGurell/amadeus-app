import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import * as activity from '../application/chat-activity.ts';
import * as providerBrand from '../application/provider-brand.ts';
import type { Agent } from '../domain/entities.ts';
import * as places from '../domain/places.ts';
import * as avatarModel from './agent-avatar-model.ts';
import * as chatListModel from './chat-list-row-model.ts';
import { sans } from './font-family.ts';
import * as subagentModel from './subagent-model.ts';
import * as theme from './theme.ts';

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
const native = { StyleSheet: { create: (s: unknown) => s }, Text: 'Text', View: 'View', TouchableOpacity: 'TouchableOpacity', Image: 'Image' };
const flatten = (s: any): any => Array.isArray(s) ? Object.assign({}, ...s.filter(Boolean).map(flatten)) : s;
const plain = (value: unknown): unknown => JSON.parse(JSON.stringify(value));

// One useState slot that survives re-renders, enough to drive the load-failure fallback.
let slot: unknown;
const react = {
  useState: (initial: unknown) => [slot === undefined ? initial : slot, (next: unknown) => { slot = next; }],
  useSyncExternalStore: (_subscribe: unknown, snapshot: () => unknown) => snapshot(),
};
// On the computer's address the picture is read by the app (use-image-uri.ts); this stands for what it has read.
let read: string | null = null;
const { AgentAvatar } = renderModule('./components/AgentAvatar.tsx', {
  react, 'react-native': native, '../font.ts': { sans }, '../subagent-model.ts': subagentModel, '../theme.ts': theme,
  './ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' }, './Icon.tsx': { Icon: 'Icon' },
  '../hooks/use-image-uri.ts': { useImageUri: (uri: string | null) => (uri?.startsWith(places.MAC_ORIGIN) ? read : uri) },
});

const config = { baseUrl: 'https://amadeus.example.com', deviceToken: 'amd_device_secret' };
const agents: Agent[] = [
  { id: 'coder', name: 'Coder', brand: 'claude', task: 'code', avatarRev: '0123456789abcdef' },
  { id: 'qa', name: 'QA', brand: 'codex', task: 'review', avatarRev: null },
];
const avatarOf = (agentId: string) => avatarModel.avatarFor({ agents, config, agentId });

test('image avatar draws an Image with the authorized, cache-pinned source and falls back to the initial on error', () => {
  slot = undefined;
  const avatar = avatarOf('coder');
  assert.equal(avatar.kind, 'image');
  if (avatar.kind !== 'image') return;
  const image = AgentAvatar({ avatar, size: 28 });
  assert.equal(image.type, 'Image');
  // Objects built inside the vm context have its prototypes; compare plain copies.
  assert.deepEqual(plain(image.props.source), {
    uri: 'https://amadeus.example.com/agents/coder/avatar?rev=0123456789abcdef',
    headers: { Authorization: 'Bearer amd_device_secret' }, cache: 'force-cache',
  });
  assert.equal(image.props.accessibilityLabel, 'Coder');
  const style = flatten(image.props.style);
  assert.equal(style.width, 28);
  assert.equal(style.borderRadius, theme.radius.md);

  image.props.onError();
  const fallback = AgentAvatar({ avatar, size: 28 });
  assert.equal(fallback.type, 'View');
  assert.equal(fallback.props.accessibilityLabel, 'Coder');
  assert.equal(fallback.props.children.props.children, 'C');

  // A new rev is a new URL and gets its own attempt.
  const next = AgentAvatar({ avatar: { ...avatar, uri: `${avatar.uri}0`, rev: `${avatar.rev}0` }, size: 28 });
  assert.equal(next.type, 'Image');
  slot = undefined;
});

test("a picture on the computer shows as its initial until read, and its device key never goes to the image loader", () => {
  slot = undefined;
  const avatar = avatarModel.avatarFor({ agents, config: { ...config, baseUrl: places.MAC_ORIGIN }, agentId: 'coder' });
  assert.equal(AgentAvatar({ avatar }).type, 'View');
  read = 'data:image/png;base64,AA==';
  assert.deepEqual(plain(AgentAvatar({ avatar }).props.source), { uri: read });
});

test('initial and logo avatars keep the size; circle shape rounds fully', () => {
  slot = undefined;
  const initial = AgentAvatar({ avatar: avatarOf('qa'), size: 24 });
  assert.equal(initial.type, 'View');
  assert.equal(initial.props.children.props.children, 'Q');
  assert.equal(flatten(initial.props.style).borderRadius, theme.radius.md);
  assert.equal(flatten(AgentAvatar({ avatar: avatarOf('qa'), size: 36, shape: 'circle' }).props.style).borderRadius, 18);
  const logo = AgentAvatar({ avatar: avatarOf('brand:claude'), size: 28 });
  assert.equal(logo.type, 'ProviderLogo');
  assert.deepEqual(plain(logo.props), { brand: 'claude', size: 28 });
});

// H6.3b: a project search's worker is a neutral search icon in the same rounded box, never a letter or a logo.
test('the search worker avatar is a labelled box with the search icon', () => {
  slot = undefined;
  const search = AgentAvatar({ avatar: avatarOf('explore-0123456789'), size: 30 });
  assert.equal(search.type, 'View');
  assert.equal(search.props.accessibilityLabel, 'Arama');
  assert.equal(flatten(search.props.style).width, 30);
  assert.equal(search.props.children.type, 'Icon');
  assert.equal(search.props.children.props.name, 'Search');
});

const sections = renderModule('./components/sidebar/SidebarSections.tsx', {
  react, 'react-native': native, '../Icon.tsx': { Icon: 'Icon' },
  '../../../application/chat-activity.ts': activity, '../../../domain/places.ts': places,
  '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': { icons: {} },
  '../../sidebar-model.ts': { snippetParts: () => null }, '../IconButton.tsx': { IconButton: 'IconButton' },
  '../../agent-avatar-model.ts': avatarModel, '../AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' },
  '../ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' },
  './ChatActivity.tsx': { ChatStatusIndicator: 'Indicator', ProjectActivityBadge: 'Badge' },
});

test('sidebar row shows the chat agent avatar in the 16px slot, and the provider logo without one', () => {
  const session = { id: 3, title: 'Sohbet', brand: 'claude', createdAt: '', chatProjectId: null, parentSessionId: null };
  const leading = (extra: object, withAvatars = true) =>
    sections.SessionRow({ session: { ...session, ...extra }, active: false, onOpen() {}, avatarOf: withAvatars ? avatarOf : undefined }).props.children[1];

  const avatar = leading({ agentId: 'coder' });
  assert.equal(avatar.type, 'AgentAvatar');
  assert.equal(avatar.props.size, 16);
  assert.equal(avatar.props.shape, 'circle');
  assert.equal(avatar.props.avatar.uri, 'https://amadeus.example.com/agents/coder/avatar?rev=0123456789abcdef');

  for (const extra of [{}, { agentId: null }, { agentId: 'qa' }, { agentId: 'ghost' }]) {
    const logo = leading(extra);
    assert.equal(logo.type, 'ProviderLogo');
    assert.equal(logo.props.brand, 'claude');
  }
  assert.equal(leading({ agentId: 'coder' }, false).type, 'ProviderLogo');
});

const { ChatListRow } = renderModule('./components/ChatListRow.tsx', {
  react, 'react-native': native,
  '../../application/chat-activity.ts': activity, '../../application/provider-brand.ts': providerBrand,
  '../agent-avatar-model.ts': avatarModel, '../chat-list-row-model.ts': chatListModel,
  '../font.ts': { font: {}, sans }, '../theme.ts': theme,
  './AgentAvatar.tsx': { AgentAvatar: 'AgentAvatar' }, './ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' },
  './sidebar/ChatActivity.tsx': { ChatStatusIndicator: 'Indicator' },
});

test('project chat row swaps the 36px provider plate for the agent avatar only when it has one', () => {
  const session = { id: 4, title: 'Sohbet', brand: 'codex', createdAt: new Date().toISOString(), chatProjectId: 1, parentSessionId: null };
  const leading = (agentId: string | null) =>
    ChatListRow({ session: { ...session, agentId }, now: new Date(), agents, avatarOf, onOpen() {} }).props.children[0].props.children[1];
  assert.equal(leading('coder').type, 'AgentAvatar');
  assert.equal(leading('coder').props.size, 36);
  assert.equal(leading('qa').type, 'ProviderLogo');
  assert.equal(leading(null).props.brand, 'codex');
});

test('a fallback replaces the initial after a load error and when there is no picture', () => {
  slot = undefined;
  const avatar = avatarOf('coder');
  const image = AgentAvatar({ avatar, size: 16, fallback: 'Logo' });
  assert.equal(image.type, 'Image');
  image.props.onError();
  assert.equal(AgentAvatar({ avatar, size: 16, fallback: 'Logo' }), 'Logo');
  assert.equal(AgentAvatar({ avatar: avatarOf('qa'), fallback: 'Logo' }), 'Logo');
  slot = undefined;
});

const sectionsWithAvatar = renderModule('./components/sidebar/SidebarSections.tsx', {
  react, 'react-native': native, '../Icon.tsx': { Icon: 'Icon' },
  '../../../application/chat-activity.ts': activity, '../../../domain/places.ts': places,
  '../../font.ts': { font: {}, sans }, '../../theme.ts': theme, '../../navigation.ts': { icons: {} },
  '../../sidebar-model.ts': { snippetParts: () => null }, '../IconButton.tsx': { IconButton: 'IconButton' },
  '../../agent-avatar-model.ts': avatarModel, '../AgentAvatar.tsx': { AgentAvatar },
  '../ProviderLogo.tsx': { ProviderLogo: 'ProviderLogo' },
  './ChatActivity.tsx': { ChatStatusIndicator: 'Indicator', ProjectActivityBadge: 'Badge' },
});

test('sidebar row falls back to the provider logo, not the initial, when the avatar fails to load', () => {
  slot = undefined;
  const session = { id: 5, title: 'Sohbet', brand: 'codex', agentId: 'coder', createdAt: '', chatProjectId: null, parentSessionId: null };
  const leading = sectionsWithAvatar.SessionRow({ session, active: false, onOpen() {}, avatarOf }).props.children[1];
  const render = () => leading.type(leading.props);
  const image = render();
  assert.equal(image.type, 'Image');
  image.props.onError();
  const logo = render();
  assert.equal(logo.type, 'ProviderLogo');
  assert.equal(logo.props.brand, 'codex');
  slot = undefined;
});

test('project chat row passes its 36px provider plate as the avatar fallback', () => {
  const session = { id: 6, title: 'Sohbet', brand: 'claude', agentId: 'coder', createdAt: new Date().toISOString(), chatProjectId: 1, parentSessionId: null };
  const leading = ChatListRow({ session, now: new Date(), agents, avatarOf, onOpen() {} }).props.children[0].props.children[1];
  assert.equal(leading.type, 'AgentAvatar');
  assert.equal(leading.props.fallback.type, 'ProviderLogo');
  assert.deepEqual(plain(leading.props.fallback.props), { brand: 'claude', size: 36 });
});
