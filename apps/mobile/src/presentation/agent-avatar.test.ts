import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import type { Agent } from '../domain/entities.ts';
import * as places from '../domain/places.ts';
import * as avatarModel from './agent-avatar-model.ts';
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
