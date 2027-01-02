import assert from 'node:assert/strict';
import test from 'node:test';
import type { ChatSearchHit, ChatSessionSummary } from '../domain/entities.ts';
import { mergeHits } from './chat-search-model.ts';

const chat = (id: number, title: string) => ({ id, title, brand: 'claude', createdAt: '2027-01-01T00:00:00Z' }) as ChatSessionSummary;
const hit = (id: number, title: string): ChatSearchHit => ({ id, title, brand: 'claude', createdAt: '2027-01-01T00:00:00Z', match: { kind: 'message', role: 'user', snippet: 'x', matchStart: 0, matchLength: 1 } });

test('titles match at once, Turkish letters included; the other side adds its own, each chat once', () => {
  const chats = [chat(1, 'IŞIK ayarı'), chat(2, 'Haftalık özet')];
  assert.deepEqual(mergeHits(chats, ' ışık ', []).map((entry) => entry.id), [1]);
  assert.deepEqual(mergeHits(chats, 'ışık', [hit(1, 'IŞIK ayarı'), hit(2, 'Haftalık özet'), hit(2, 'Haftalık özet')]).map((entry) => [entry.id, entry.match.kind]), [[1, 'title'], [2, 'message']]);
  assert.deepEqual(mergeHits(chats, ' ', [hit(1, 'a')]), []);
});
