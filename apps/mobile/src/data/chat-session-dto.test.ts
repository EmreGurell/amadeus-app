import assert from 'node:assert/strict';
import test from 'node:test';
import { toRecord, type SessionDto } from './chat-session-dto.ts';

const dto: SessionDto = { id: 3, title: 'Sohbet', created_at: '2026-12-01T00:00:00.000Z', parent_session_id: null };

test('carries the last activity of a chat, and null when the backend has none', () => {
  assert.equal(toRecord({ ...dto, last_activity_at: '2026-12-13T09:00:00.000Z' }).lastActivityAt, '2026-12-13T09:00:00.000Z');
  assert.equal(toRecord(dto).lastActivityAt, null);
});
