import assert from 'node:assert/strict';
import test from 'node:test';
import { createLoadChatHistoryUseCase } from './load-chat-history.ts';

const config = { baseUrl: 'https://example.test', deviceToken: 't', sessionId: 's' };
const wire = (extra: object) => ({ kind: 'text', text: 'x', tool: null, input: null, output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null, ...extra });

test('history maps stored items and gives id-less ones stable positional ids', async () => {
  const load = createLoadChatHistoryUseCase({ snapshot: async () => ({ count: 0, lastId: null, itemIds: [] }), append: async () => {}, list: async () => [wire({ id: 'keep' }), wire({}), wire({ kind: 'tool', tool: 'grep', output: 'o' })] });
  const items = await load(config, 1);
  assert.deepEqual(items.map(i => i.id), ['keep', 'history-1', 'history-2']);
  assert.equal(items[2]?.completed, true);
});
