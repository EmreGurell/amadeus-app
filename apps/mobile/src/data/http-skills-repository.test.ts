import assert from 'node:assert/strict';
import test from 'node:test';
import { createHttpSkillsRepository } from './http-skills-repository.ts';

test('promptSkills keeps prompt skills only and fills a missing description', async () => {
  const repo = createHttpSkillsRepository((async (url: string, init?: RequestInit) => {
    assert.equal(url, 'https://example.test/skills');
    assert.equal((init?.headers as Record<string, string>).Authorization, 'Bearer tok');
    return Response.json([
      { id: 'a', name: 'Özet', description: 'kısalt', type: 'prompt', source: 'authored', active: true, gateway_synced: true, content: 'Kısalt' },
      { id: 'b', name: 'Bağlayıcı', type: 'connector' },
      { id: 'c', name: 'Plan', description: null, type: 'prompt', source: 'github', active: false, gateway_synced: false, content: null },
      { id: 'd', name: 'Eksik', type: 'prompt' },
    ]);
  }) as unknown as typeof fetch);
  assert.deepEqual(await repo.promptSkills({ baseUrl: 'https://example.test', deviceToken: 'tok', sessionId: 's' }), [
    { id: 'a', name: 'Özet', description: 'kısalt', active: true, gatewaySynced: true, source: 'authored', content: 'Kısalt' },
    { id: 'c', name: 'Plan', description: '', active: false, gatewaySynced: false, source: 'github', content: null },
    // Fields the backend did not send count as unusable, never as available.
    { id: 'd', name: 'Eksik', description: '', active: false, gatewaySynced: false, source: '', content: null },
  ]);
});
