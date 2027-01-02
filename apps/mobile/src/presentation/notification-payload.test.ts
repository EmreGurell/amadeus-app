import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import { chatHrefFromData } from '../application/notification-payload.ts';
import { createLiveChats } from '../application/live-chats.ts';
import * as policy from '../application/notification-policy.ts';
import * as places from '../domain/places.ts';

// H7.3a-2 fix 1: what a notification hands the system, its data included, names the chat by its id only; the screen a
// tap opens reads the chat's title from its record.

const SECRET = 'API_KEY=sk-live-123 ~/.ssh/id_rsa';

function load(file: string, mocks: Record<string, unknown>): Record<string, any> {
  const code = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  const exports: Record<string, any> = {};
  // A module the test does not name only has to import: each of its exports is a function that returns nothing.
  const blank = () => new Proxy({}, { get: (_target, name) => (name === '__esModule' ? true : () => undefined) });
  runInNewContext(code, { exports, encodeURIComponent, require: (id: string) => mocks[id] ?? blank() });
  return exports;
}

// The real hook and the real notification module, up to what the system is given.
async function scheduledFor(event: object, record: object | null, config: object = {}): Promise<any[]> {
  const scheduled: any[] = [];
  const notifications = load('./notifications.ts', {
    'react-native': { AppState: { currentState: 'background' }, Platform: { OS: 'ios' } },
    'expo-notifications': {
      getPermissionsAsync: async () => ({ granted: true }),
      scheduleNotificationAsync: async (request: unknown) => { scheduled.push(request); },
    },
  });
  let onEvent!: (event: object) => void;
  const { useChatConversation } = load('./hooks/use-chat-conversation.ts', {
    react: { useCallback: (fn: unknown) => fn, useEffect: () => {}, useRef: (current: unknown) => ({ current }), useSyncExternalStore: () => ({}) },
    '@amadeus/chat-core': { toWire: () => [] },
    '../container.ts': { container: {}, serverResumeCapability: {} },
    '../../application/live-chats.ts': { createLiveChats },
    '../../application/chat-persister.ts': { createChatPersister: (_deps: unknown, init: { sessionId: number | null }) => ({ sessionId: init.sessionId }) },
    '../../application/chat-session.ts': { createChatSession: (options: any) => { onEvent = options.onEvent; return {}; } },
    '../../application/notification-policy.ts': policy,
    '../notifications.ts': notifications, '../../domain/places.ts': places,
  });
  useChatConversation({ config, record, workdir: null, history: [], target: null, planScope: 'x', brand: 'claude' });
  onEvent(event);
  await new Promise((resolve) => setImmediate(resolve));
  return scheduled;
}

for (const event of [
  { type: 'user_notice', id: 'ntc_1', title: SECRET, message: SECRET },
  { type: 'user_file', id: 'fil_1', caption: SECRET, files: [{ attachment_id: 'a1', name: SECRET, mime: 'text/plain', size: 1 }] },
  { type: 'user_artifact', id: 'uar_1', artifact_id: 'art_0123456789abcdef', version: 1, title: SECRET, attachment_id: 'a1', size: 1 },
  { type: 'done', text: SECRET },
  { type: 'approval_request', summary: SECRET, input: { command: SECRET } },
  { type: 'approval_request', kind: 'question', summary: SECRET },
  { type: 'error', terminal: true, message: SECRET },
]) {
  test(`the whole payload of a notification (${event.type}${'kind' in event ? ', question' : ''}) carries the chat's id and no text of the chat`, async () => {
    const scheduled = await scheduledFor(event, { id: 7, title: SECRET, agentId: null, brand: 'claude' });
    assert.equal(scheduled.length, 1);
    const payload = decodeURIComponent(JSON.stringify(scheduled[0]));
    assert.doesNotMatch(payload, /sk-live|API_KEY|id_rsa|title=/);
    assert.equal(scheduled[0].content.data.href, '/sohbet/7');
  });
}

test('a new chat without a record still has no link', async () => {
  const scheduled = await scheduledFor({ type: 'done' }, null);
  assert.equal(scheduled.length, 1);
  assert.equal('data' in scheduled[0].content, false);
});

function headingOf(title: string | undefined, stored: object): string {
  const jsx = (type: any, props: Record<string, any>) => ({ type, props });
  const view = load('./components/ChatView.tsx', {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    react: { useEffect: () => {}, useMemo: (fn: () => unknown) => fn(), useRef: (current: unknown) => ({ current }),
      useState: (initial: unknown) => [typeof initial === 'function' ? initial() : initial, () => {}] },
    'react-native': { StyleSheet: { create: (styles: unknown) => styles } },
    '../theme.ts': { colors: {}, radius: {}, spacing: {}, typography: { fontSize: {}, fontWeight: {} } },
    '../font.ts': { font: {}, sans: () => ({}) },
    '../navigation.ts': { icons: {} },
    '../hooks/use-agents.ts': { useAgents: () => ({ agents: [], status: 'ready' }) },
    '../hooks/use-stored-chat.ts': { useStoredChat: () => stored },
    '../hooks/use-stored-agent-check.ts': { useStoredAgentCheck: () => ({}) },
    './ScreenHeader.tsx': { ScreenHeader: 'ScreenHeader' },
  }).StoredChatView({ config: {}, sessionId: 7, title });
  const find = (node: any): string | undefined => Array.isArray(node) ? node.map(find).find(Boolean)
    : node?.props ? (typeof node.props.title === 'string' ? node.props.title : find(node.props.children)) : undefined;
  return find(view)!;
}

test('a chat opened without a title in its route takes it from its record, else a neutral one', () => {
  const record = { id: 7, title: 'Paketleme', agentId: null, brand: 'claude', model: null, effort: null, cliSessionId: '' };
  const ready = { status: 'ready', record, items: [], workdir: null };
  assert.equal(headingOf(undefined, ready), 'Paketleme');
  assert.equal(headingOf('', ready), 'Paketleme');
  assert.equal(headingOf('Çekmecedeki ad', ready), 'Çekmecedeki ad');
  assert.equal(headingOf(undefined, { ...ready, record: { ...record, title: ' ' } }), 'Sohbet');
  // Nothing is named before it is there; a chat that is gone says so itself.
  assert.equal(headingOf(undefined, { status: 'loading', record: null }), undefined);
});

test("a chat on the computer opens as the computer's, not as the server's chat with the same number", async () => {
  const [scheduled] = await scheduledFor({ type: 'done', text: '' }, { id: 7, title: 't', agentId: null, brand: 'claude' }, { baseUrl: places.MAC_ORIGIN });
  const { href } = scheduled.content.data;
  assert.equal(chatHrefFromData({ href }), href);
  const appId = Number(href.split('/').at(-1));
  assert.deepEqual([places.placeOfChat(appId), places.ownChatId(appId)], ['mac', 7]);
});
