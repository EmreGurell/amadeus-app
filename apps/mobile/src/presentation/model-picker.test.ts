import assert from 'node:assert/strict';
import test from 'node:test';
import { filterPickerRows, initialPickerTab, matchesQuery, PICKER_BRANDS } from './model-picker.ts';

// Same cases as dashboard-v2/tests/model-picker-panel.test.tsx:67-80.
test('search matches Turkish and English casing and trims the query', () => {
  assert.equal(matchesQuery(['GPT-ID'], 'id'), true);
  assert.equal(matchesQuery(['\u0130\u0073\u0074\u0061\u006e\u0062\u0075\u006c'], '\u0069\u0073\u0074\u0061\u006e\u0062\u0075\u006c'), true);
  assert.equal(matchesQuery(['\u0049\u0073\u0074\u0061\u006e\u0062\u0075\u006c'], '\u0131\u0073\u0074\u0061\u006e\u0062\u0075\u006c'), true);
  assert.equal(matchesQuery(['Opus'], 'sonnet'), false);
  assert.deepEqual(filterPickerRows([{ label: 'A' }, { label: 'B', search: ['xyz'] }], ' xy '), [{ label: 'B', search: ['xyz'] }]);
});

test('search uses labels and supplemental terms, preserves order, and treats a phrase literally', () => {
  const rows = [{ label: 'Varsayılan' }, { label: 'Opus 9', search: ['claude-opus-9'] }, { label: 'Planner', search: ['codex'] }];
  assert.equal(filterPickerRows(rows, '  '), rows);
  assert.deepEqual(filterPickerRows(rows, 'CLAUDE-OPUS'), [rows[1]]);
  assert.deepEqual(filterPickerRows(rows, 'codex'), [rows[2]]);
  assert.deepEqual(filterPickerRows(rows, 'opus claude'), []);
  assert.deepEqual(filterPickerRows(rows, 'missing'), []);
});

test('initial tab follows the current usable provider, otherwise Agents', () => {
  assert.equal(initialPickerTab(null, ['claude']), 'agents');
  assert.equal(initialPickerTab({ kind: 'agent', agent: { id: 'a', name: 'A', brand: 'claude', task: '' } }, ['claude']), 'agents');
  assert.equal(initialPickerTab({ kind: 'brand', brand: 'codex' }, ['claude', 'codex']), 'codex');
  assert.equal(initialPickerTab({ kind: 'brand', brand: 'codex' }, ['claude']), 'agents');
  assert.deepEqual(PICKER_BRANDS, ['claude', 'codex', 'ollama']);
});
