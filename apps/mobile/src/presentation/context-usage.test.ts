import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { URL } from 'node:url';
import { runInNewContext } from 'node:vm';
import ts from 'typescript';
import type { TranscriptItem } from '@amadeus/chat-core';
import { createChatSession } from '../application/chat-session.ts';
import { createHttpChatTransport } from '../data/http-chat-transport.ts';
import { toChatRows } from './chat-view-model.ts';
import * as model from './context-usage.ts';
import * as theme from './theme.ts';

test('desktop thresholds use rounded percentages, including zero and full context', () => {
  for (const [tokens, percent, level] of [
    [0, 0, 'ok'], [74_400, 74, 'ok'], [74_500, 75, 'warn'], [75_000, 75, 'warn'],
    [89_400, 89, 'warn'], [89_500, 90, 'high'], [90_000, 90, 'high'], [100_000, 100, 'high'],
  ] as const) {
    const usage = model.contextUsageOf({ contextTokens: tokens, contextWindow: 100_000 })!;
    assert.deepEqual(usage, { tokens, window: 100_000, percent, level });
    assert.equal(model.contextUsageLabel(usage), level === 'ok' ? `Bağlam %${percent}` : `Bağlam doluyor · %${percent}`);
  }
  assert.equal(model.formatContextTokens(999), '999');
  assert.equal(model.formatContextTokens(150_500), '150,5K');
});

test('missing, invalid or inconsistent numbers never produce a gauge', () => {
  for (const report of [undefined, {}, { contextTokens: 10 }, { contextWindow: 100 },
    { contextTokens: 101, contextWindow: 100 }, { contextTokens: 0, contextWindow: 0 },
    ...[-1, 1.5, '10', null, NaN, Infinity].flatMap(value => [
      { contextTokens: value, contextWindow: 100 }, { contextTokens: 0, contextWindow: value },
    ]),
  ]) assert.equal(model.contextUsageOf(report), null);
});

test('HTTP stream and chat session retain gateway context numbers through to the last-turn row', async () => {
  const config = { baseUrl: 'https://example.test', deviceToken: 'fixture', sessionId: 'fixture' };
  const reports = [
    { context_tokens: 80, context_window: 100 }, {}, { context_tokens: 40 },
    { context_tokens: 101, context_window: 100 },
  ];
  const transport = createHttpChatTransport({ fetcher: (async () => new Response(
    JSON.stringify({ type: 'done', input_tokens: 500, output_tokens: 200, ...reports.shift() }) + '\n',
  )) as typeof fetch });
  const session = createChatSession({ transport, getConfig: () => config });
  const send = async () => {
    session.send('soru');
    await new Promise<void>(resolve => {
      const check = () => { if (!session.getState().streaming) { unsubscribe(); resolve(); } };
      const unsubscribe = session.subscribe(check);
      check();
    });
    return toChatRows(session.getState().transcript.items, false).filter(row => row.kind === 'context');
  };
  const rows = await send();
  assert.equal(rows.length, 1);
  assert.equal(rows[0]!.usage.percent, 80);
  assert.equal(session.getState().transcript.items.at(-1)?.contextTokens, 80);
  // Even with an earlier valid report, absent, incomplete and broken newer reports stay hidden.
  for (let i = 0; i < 3; i++) assert.deepEqual(await send(), []);
});

test('only the newest turn report appears; new turns and unreported done events hide stale context', () => {
  const items: TranscriptItem[] = [
    { id: 'u1', kind: 'user' as const, text: 'soru' },
    { id: 'd1', kind: 'done' as const, contextTokens: 20, contextWindow: 100 },
    { id: 'u2', kind: 'user' as const, text: 'soru' },
    { id: 'd2', kind: 'done' as const, contextTokens: 90, contextWindow: 100 },
  ];
  const gauges = (entries: typeof items, active = false) => toChatRows(entries, active).filter(row => row.kind === 'context');
  assert.equal(gauges(items).length, 1);
  assert.equal(gauges(items)[0]!.usage.percent, 90);
  assert.deepEqual(gauges(items.slice(0, -1), true), []);
  assert.deepEqual(gauges([...items, { id: 'd3', kind: 'done' }]), []);
  assert.deepEqual(toChatRows([...items, { id: 'room', kind: 'room_update' }], true).filter(row => row.kind === 'context'), []);
});

test('native gauge renders desktop dimensions, Classic colors, warning text and accessible values', () => {
  const jsx = (type: unknown, props: any) => ({ type, props });
  const exports: Record<string, any> = {};
  const mocks: Record<string, unknown> = {
    'react/jsx-runtime': { jsx, jsxs: jsx },
    'react-native': { StyleSheet: { create: (styles: unknown) => styles }, Text: 'Text', View: 'View' },
    '../context-usage.ts': model, '../font.ts': { font: { sans: 'System' } }, '../theme.ts': theme,
  };
  const code = ts.transpileModule(readFileSync(new URL('./components/ContextGauge.tsx', import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  }).outputText;
  runInNewContext(code, { exports, require: (id: string) => {
    assert.ok(id in mocks, `Unexpected import: ${id}`);
    return mocks[id];
  } });
  for (const [percent, fill, ink] of [
    [25, `${theme.colors.mutedForeground}99`, theme.colors.textDim],
    [80, theme.colors.warning, theme.colors.warning], [95, theme.colors.error, theme.colors.error],
  ] as const) {
    const usage = model.contextUsageOf({ contextTokens: percent, contextWindow: 100 })!;
    const root = exports.ContextGauge({ usage });
    assert.equal(root.props.accessibilityRole, 'progressbar');
    assert.equal(root.props.accessibilityValue.now, percent);
    assert.equal(root.props.accessibilityLabel, `Bağlam ${percent}% dolu`);
    assert.equal(root.props.accessibilityHint, `${percent} / 100 token`);
    assert.ok(root.props.style.minHeight >= 40);
    const [track, label] = root.props.children;
    assert.equal(track.props.style.width, 40);
    assert.equal(track.props.style.height, 5);
    assert.equal(track.props.style.backgroundColor, theme.colors.muted);
    assert.equal(track.props.children.props.style[1].backgroundColor, fill);
    assert.equal(track.props.children.props.style[1].width, `${percent}%`);
    assert.equal(label.props.style[1].color, ink);
    assert.equal(label.props.style[0].fontSize, 12);
    assert.equal(label.props.children, model.contextUsageLabel(usage));
  }
});
