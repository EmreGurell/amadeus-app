import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import * as chatCore from '@amadeus/chat-core';
import ts from 'typescript';
import * as policy from '../application/notification-policy.ts';
import * as seenStore from '../application/subagent-notices-seen.ts';
import { mapSubagent } from '../data/http-subagents-repository.ts';
import type { SubagentEvent } from '../domain/subagents.ts';
import * as boardModel from './board-tasks-model.ts';
import * as subagentModel from './subagent-model.ts';

// H7.3e-1b: what a sub-agent hands to the person is drawn in its own transcript; the main chat has a mark of it and, in
// the background, a notification with a fixed text.

const AT = '2026-12-10T10:05:00Z';
const SECRET = 'API_KEY=sk-live-123';
const source = { kind: 'agent', id: 'coder', name: 'Co\u{202E}der\n' };
const NOTICE = { type: 'user_notice', id: 'ntc_1', title: 'Durum', message: 'yarısı bitti', at: AT, source, retry_at: '0001-01-01T00:00:00Z' };
const FILE = { type: 'user_file', id: 'fil_1', at: AT, caption: 'rapor burada', source, files: [
  { attachment_id: 'f1', name: 'rapor.md', mime: 'text/markdown', size: 2048 }, { attachment_id: 'f2', name: 'sayfa.html', mime: 'text/html', size: 10 }] };
const PAGE = { type: 'user_artifact', id: 'uar_1', at: AT, title: 'Haftalık rapor', artifact_id: 'art_0123456789abcdef', version: 1,
  attachment_id: 'a'.repeat(32), size: 2048, source };
const log = (...entries: [string, object][]): SubagentEvent[] => entries.map(([type, payload], index) => ({ seq: index + 1, type, payload: payload as Record<string, unknown> }));

interface Element { type: any; props: Record<string, any> }
const jsx = (type: any, props: Element['props']) => ({ type, props });
function nodes(root: any): Element[] {
  if (Array.isArray(root)) return root.flatMap(nodes);
  if (!root || typeof root !== 'object') return [];
  return [root, ...nodes(typeof root.type === 'function' ? root.type(root.props) : root.props?.children)];
}
const text = (root: any): string => nodes(root).filter((node) => node.type === 'Text').map((node) => [node.props.children].flat(9)
  .filter((child) => typeof child === 'string' || typeof child === 'number').join('')).join(' | ');

function load(file: string, mocks: Record<string, unknown>, globals: object = {}): Record<string, any> {
  const code = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  const exports: Record<string, any> = {};
  const blank = () => new Proxy({}, { get: (_target, name) => (name === '__esModule' ? true : typeof name === 'string' ? name : undefined) });
  const styles = { colors: {}, radius: {}, spacing: {}, typography: { fontSize: {}, fontWeight: {}, lineHeight: {} } };
  const base: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx }, '@amadeus/chat-core': chatCore, '../theme.ts': styles, '../font.ts': { font: {}, sans: () => ({}) },
    'react-native': { StyleSheet: { create: (s: unknown) => s }, Text: 'Text', View: 'View', ScrollView: 'ScrollView', TouchableOpacity: 'TouchableOpacity' },
  };
  runInNewContext(code, { exports, AbortController, Date, ...globals, require: (id: string) => mocks[id] ?? base[id] ?? blank() });
  return exports;
}

test('a sub-agent\'s deliveries are the main chat\'s rows, in their place, with the sender\'s name', () => {
  const lines = subagentModel.eventsToLines(log(['assistant.message', { content: 'Hazırlıyorum' }], ['user_notice', NOTICE], ['user_file', FILE],
    ['user_notice', NOTICE], ['user_artifact', PAGE], ['turn.completed', {}]));
  assert.deepEqual(lines.map((line) => line.kind), ['text', 'delivery', 'delivery', 'delivery', 'done']);
  const rows = lines.flatMap((line) => line.row ? [line.row] : []);
  assert.deepEqual(rows.map((row) => [row.kind, 'source' in row && row.source]), [['notice', 'Coder'], ['files', 'Coder'], ['page', 'Coder']]);
  assert.ok(rows[1]?.kind === 'files');
  assert.deepEqual(rows[1].files.map((file) => file.hint), ['Masaüstünde açılabilir', 'Masaüstünde indirilebilir']);
  assert.ok(rows[2]?.kind === 'page');
  assert.equal(rows[2].hint, 'Masaüstünde görüntülenebilir');
});

test('a damaged delivery is left out, the rest stays', () => {
  const lines = subagentModel.eventsToLines(log(['user_notice', {}], ['user_notice', { id: 5, message: {} }], ['user_file', { ...FILE, files: 'x' }],
    ['user_artifact', { ...PAGE, artifact_id: '../x' }], ['assistant.message', { content: 'Sürüyor' }], ['user_notice', { ...NOTICE, source: 5 }]));
  assert.deepEqual(lines.map((line) => line.kind), ['text', 'delivery']);
  assert.equal('source' in lines[1]!.row!, false);
});

test('the transcript draws a delivery with the main chat\'s row component, which names the sender', () => {
  const { MessageRow } = load('./components/MessageRow.tsx', {});
  const { SubagentTranscript } = load('./components/SubagentTranscript.tsx', { './MessageRow.tsx': { MessageRow } });
  const drawn = text(SubagentTranscript({ lines: subagentModel.eventsToLines(log(['user_notice', NOTICE], ['user_file', { ...FILE, caption: '', at: '' }], ['user_artifact', PAGE])) }));
  assert.match(drawn, /yarısı bitti/);
  assert.match(drawn, /rapor\.md/);
  assert.match(drawn, /Haftalık rapor/);
  assert.equal(drawn.match(/Coder/g)?.length, 3);
});

test('last_notice of the list is mapped; a malformed one is none', () => {
  const dto = { agent_id: 'coder', session_id: 's1' };
  assert.deepEqual(mapSubagent({ ...dto, last_notice: { id: 'n1', at: AT, kind: 'file', name: SECRET } }).lastNotice, { id: 'n1', at: AT, kind: 'file' });
  for (const bad of [undefined, null, 5, { id: 5, kind: 'file' }, { id: 'n1', kind: 'x' }]) assert.equal(mapSubagent({ ...dto, last_notice: bad }).lastNotice, undefined);
});

const sub = (id: string, notice?: { id: string; kind: string; at?: string }) =>
  mapSubagent({ agent_id: id, session_id: `s-${id}`, state: 'working', last_notice: notice && { at: AT, ...notice } });

test('the sub-agent list says who handed over what', () => {
  const { SubagentsList } = load('./components/SubagentsList.tsx', { '../subagent-model.ts': subagentModel });
  const drawn = text(SubagentsList({ subagents: [sub('brand:claude', { id: 'n1', kind: 'artifact' }), sub('other')], nameOf: (id: string) => id,
    avatarFor: (id: string) => ({ kind: 'initial', name: id === 'brand:claude' ? 'Claude' : id }), now: 0, onOpen: () => {} }));
  assert.match(drawn, /Claude sayfa hazırladı/);
  assert.doesNotMatch(drawn, /other (haber|dosya|sayfa)/);
});

test('the strip names the newest sender, counts the rest and opens its transcript', () => {
  const { SubagentNoticeStrip } = load('./components/SubagentNoticeStrip.tsx', {});
  const opened: string[] = [];
  const strip = (waiting: unknown[]) => SubagentNoticeStrip({ waiting, nameOf: () => 'Coder', onOpen: (s: { agentId: string }) => opened.push(s.agentId) });
  assert.equal(strip([]), null);
  const one = strip([sub('coder', { id: 'n1', kind: 'file' })]);
  assert.match(text(one), /Coder dosya gönderdi/);
  assert.doesNotMatch(text(one), /haber daha/);
  const two = strip([sub('coder', { id: 'n1', kind: 'notice' }), sub('b', { id: 'n2', kind: 'notice' })]);
  assert.match(text(two), /Coder haber verdi.*1 haber daha/);
  nodes(two).find((node) => node.type === 'TouchableOpacity')!.props.onPress();
  assert.deepEqual(opened, ['coder']);
});

test('opened notices are remembered by id over a restart, a failing store breaks nothing', async () => {
  const kept = new Map<string, string>([['amadeus.subagent-notices-seen', '["old"]']]);
  const store = { get: async (key: string) => kept.get(key) ?? null, set: async (key: string, value: string) => { kept.set(key, value); }, remove: async () => {} };
  let told = 0;
  const stop = seenStore.subscribeSeenSubagentNotices(() => { told += 1; });
  await seenStore.bindSubagentNoticeStorage(store);
  seenStore.markSubagentNoticeSeen('opened');
  stop();
  assert.deepEqual(seenStore.seenSubagentNoticeIds(), ['old', 'opened']);
  assert.equal(told, 2);
  assert.equal(kept.get('amadeus.subagent-notices-seen'), '["old","opened"]');
  const broken = async () => { throw new Error('full'); };
  await seenStore.bindSubagentNoticeStorage({ get: broken, set: broken, remove: broken });
  seenStore.markSubagentNoticeSeen('next');
  await new Promise((resolve) => setImmediate(resolve));
  assert.ok(seenStore.seenSubagentNoticeIds().includes('next'));
});

// The real hooks over a fake React that keeps state between renders, and a clock the test moves.
function chat(list: () => Promise<object>, chatId: number | null) {
  const timers: (() => void)[] = [];
  const told: { title: string; body: string; href?: string }[] = [];
  const slots: any[] = [];
  let at = 0;
  const effects: (() => void)[] = [];
  const same = (a?: unknown[], b?: unknown[]) => Boolean(a && b && a.length === b.length && a.every((value, index) => Object.is(value, b[index])));
  const react = {
    useState: (initial: any) => {
      const slot = at++;
      if (!(slot in slots)) slots[slot] = { value: typeof initial === 'function' ? initial() : initial };
      const cell = slots[slot];
      return [cell.value, (next: any) => { cell.value = typeof next === 'function' ? next(cell.value) : next; }];
    },
    useRef: (current: unknown) => { const slot = at++; return slots[slot] ??= { current }; },
    useCallback: (fn: unknown) => { at++; return fn; },
    useSyncExternalStore: (_subscribe: unknown, get: () => unknown) => { at++; return get(); },
    useEffect: (fn: () => (() => void) | undefined, deps?: unknown[]) => {
      const slot = at++;
      if (same(slots[slot]?.deps, deps)) return;
      const before = slots[slot];
      slots[slot] = { deps };
      effects.push(() => { before?.clean?.(); slots[slot].clean = fn(); });
    },
  };
  const subagentsHook = load('./hooks/use-subagents.ts', {
    react, '../container.ts': { container: { subagents: { list } } }, '../board-tasks-model.ts': boardModel,
    'react-native': { AppState: { addEventListener: () => ({ remove() {} }) } },
  }, { setTimeout: (fn: () => void) => timers.push(fn), clearTimeout: () => {} });
  const { useSubagentNotices } = load('./hooks/use-subagent-notices.ts', {
    react, './use-subagents.ts': subagentsHook, '../../application/notification-policy.ts': policy, '../../application/subagent-notices-seen.ts': seenStore,
    '../notifications.ts': { notifyInBackground: async (notification: { title: string; body: string }, href?: string) => { told.push({ ...notification, ...(href ? { href } : {}) }); } },
  });
  const config = { baseUrl: 'https://x', deviceToken: 't' };
  const settle = () => new Promise((resolve) => setImmediate(resolve));
  const render = async (cli: string | null): Promise<string[]> => {
    at = 0;
    useSubagentNotices(config, cli, chatId);
    effects.splice(0).forEach((run) => run());
    await settle();
    at = 0;
    // Copied: the hook's array belongs to the other realm.
    return [...useSubagentNotices(config, cli, chatId)].map((entry: { agentId: string }) => entry.agentId);
  };
  // The task ids the hook gives for cli in one render, before its request for a new chat has answered.
  const board = (cli: string | null): string[] => { at = 0; const { tasks } = subagentsHook.useSubagents(config, cli); effects.length = 0; return [...tasks].map((task: { id: string }) => task.id); };
  const poll = async () => { timers.splice(0).forEach((run) => run()); await settle(); };
  return { render, poll, told, board };
}
const room = (...subagents: object[]) => ({ roomId: 'r1', subagents });

test('news since the chat was opened is told once, with the fixed text and the chat\'s id only', async () => {
  let answer: object = room(sub('coder', { id: 'a1', kind: 'notice' }));
  const { render, poll, told } = chat(async () => answer, 7);
  assert.deepEqual(await render('c1'), ['coder']);
  assert.deepEqual(told, []);
  answer = room(sub('coder', { id: 'a2', kind: 'file' }), sub('b', { id: 'a3', kind: 'artifact', at: '2026-12-10T11:00:00Z' }));
  await poll();
  await poll();
  assert.deepEqual(told, [{ title: 'Haber var', body: 'Bir dosya gönderildi', href: '/sohbet/7' }, { title: 'Haber var', body: 'Bir sayfa hazırlandı', href: '/sohbet/7' }]);
  // Newest first; an opened one is no longer waiting.
  assert.deepEqual(await render('c1'), ['b', 'coder']);
  seenStore.markSubagentNoticeSeen('a3');
  assert.deepEqual(await render('c1'), ['coder']);
});

test('a new chat: nothing is read without a session, and its notification has no link', async () => {
  let reads = 0;
  let answer: object = { roomId: null, subagents: [] };
  const { render, poll, told } = chat(async () => { reads += 1; return answer; }, null);
  assert.deepEqual(await render(null), []);
  assert.equal(reads, 0);
  await render('c1');
  answer = room(sub('coder', { id: 'b1', kind: 'notice' }));
  await poll();
  assert.deepEqual(told, [{ title: 'Haber var', body: 'Bir iş sana haber verdi' }]);
});

test('a failed read is not an empty list', async () => {
  let fail = false;
  const { render, poll, told } = chat(async () => { if (fail) throw new Error('offline'); return room(sub('coder', { id: 'c1', kind: 'notice' })); }, 7);
  await render('c1');
  fail = true;
  await poll();
  fail = false;
  await poll();
  assert.deepEqual(told, []);
});

test("a chat's task board stays over a failed poll and is never shown for another chat", async () => {
  let fail = false;
  const tasks = [{ id: '1', subject: 'x', status: 'pending', blockedBy: [] }];
  const { render, poll, board } = chat(async () => { if (fail) throw new Error('offline'); return { ...room(), tasks }; }, 7);
  await render('c1');
  assert.deepEqual(board('c1'), ['1']);
  fail = true;
  await poll();
  assert.deepEqual(board('c1'), ['1']);
  assert.deepEqual(board('c2'), []);
});
