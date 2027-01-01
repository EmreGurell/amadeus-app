import assert from 'node:assert/strict';
import test from 'node:test';
import type { Agent, Task } from '../domain/entities.ts';
import { agentsView } from './agents-view.ts';

const agents: Agent[] = [{ id: 'coder', name: 'Coder', brand: 'claude', task: '' }, { id: 'qa', name: 'QA', brand: 'codex', task: '' }, { id: 'free', name: 'Boşta', brand: 'claude', task: '' }];
const task = (id: number, status: string, extra: Partial<Task> = {}): Task => ({ id, prompt: `iş\n ${id}`, status, mode: 'solo', requestedAgentId: null, assignedAgentId: 'coder', updatedAt: '', output: null, errorMessage: null, completedAt: null, ...extra });

test('who waits for the person comes first, and a bot with work is not free', () => {
  const view = agentsView([task(1, 'running'), task(2, 'done', { assignedAgentId: 'qa', errorMessage: 'verification_pending: bak' }), task(3, 'done'), task(4, 'pending')], agents);
  assert.deepEqual(view.waiting.map((row) => [row.name, row.detail]), [['QA', 'İnceleme bekliyor: iş 2']]);
  assert.deepEqual(view.working.map((row) => row.detail), ['iş 1', 'Sırada: iş 4']);
  assert.deepEqual(view.idle.map((agent) => agent.id), ['free']);
  assert.deepEqual(view.ended.map((row) => row.task.id), [3]);
});
