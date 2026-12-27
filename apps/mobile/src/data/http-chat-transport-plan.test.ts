import assert from 'node:assert/strict';
import test from 'node:test';
import { ApprovalGoneError } from '../domain/errors.ts';
import { createHttpChatTransport } from './http-chat-transport.ts';

// Plan approval bodies (desktop lib/plan-approval.ts planAnswerBody). A device's body passes the backend proxy's
// allowlist or gets a 403 there (apps/dashboard/backend/src/gateway-proxy.ts deviceDecisionBody).
const config = { baseUrl: 'https://example.com', deviceToken: 'synthetic-device', sessionId: 'synthetic-session' };

function answerBodies() {
  const bodies: unknown[] = [];
  const t = createHttpChatTransport({ fetcher: (async (_url: string, init?: RequestInit) => {
    bodies.push(JSON.parse(String(init?.body)));
    return new Response(null, { status: 204 });
  }) as unknown as typeof fetch });
  return { t, bodies };
}

test('a plan approval carries the continue mode with "once"', async () => {
  const { t, bodies } = answerBodies();
  await t.decideApproval(config, 'ap1', 'once', { mode: 'acceptEdits' });
  await t.decideApproval(config, 'ap1', 'once', { mode: 'default' });
  assert.deepEqual(bodies, [{ decision: 'once', mode: 'acceptEdits' }, { decision: 'once', mode: 'default' }]);
});

test('a plan rejection carries the trimmed note; an empty note leaves the field out', async () => {
  const { t, bodies } = answerBodies();
  await t.decideApproval(config, 'ap1', 'deny', { message: '  Önce testi yaz  ' });
  await t.decideApproval(config, 'ap1', 'deny', { message: '   ' });
  await t.decideApproval(config, 'ap1', 'deny', { message: '' });
  await t.decideApproval(config, 'ap1', 'deny');
  assert.deepEqual(bodies, [{ decision: 'deny', message: 'Önce testi yaz' }, { decision: 'deny' }, { decision: 'deny' }, { decision: 'deny' }]);
  for (const body of bodies) if ('message' in (body as object)) assert.notEqual((body as { message: string }).message, '');
});

test('mode never rides with a rejection and a note never with an approval; absent options send the bare decision', async () => {
  const { t, bodies } = answerBodies();
  await t.decideApproval(config, 'ap1', 'deny', { mode: 'acceptEdits', message: 'x' });
  await t.decideApproval(config, 'ap1', 'once', { message: 'x' });
  await t.decideApproval(config, 'ap1', 'once');
  assert.deepEqual(bodies, [{ decision: 'deny', message: 'x' }, { decision: 'once' }, { decision: 'once' }]);
});

// The proxy rule, restated here (the mobile app cannot import backend code). If deviceDecisionBody changes, change this.
const MAX_PLAN_NOTE_CHARS = 2000;
function proxyAccepts(body: Record<string, unknown>): boolean {
  if (Object.keys(body).some((key) => key !== 'decision' && key !== 'mode' && key !== 'message')) return false;
  const { decision, mode, message } = body;
  if (decision !== 'once' && decision !== 'deny') return false;
  if (mode !== undefined && (decision !== 'once' || (mode !== 'default' && mode !== 'acceptEdits'))) return false;
  if (message !== undefined) {
    if (decision !== 'deny' || typeof message !== 'string') return false;
    if (message === '' || [...message].length > MAX_PLAN_NOTE_CHARS) return false;
  }
  return true;
}

test('the restated proxy rule matches its known cases', () => {
  for (const ok of [{ decision: 'once' }, { decision: 'deny' }, { decision: 'once', mode: 'default' }, { decision: 'once', mode: 'acceptEdits' },
    { decision: 'deny', message: 'x' }, { decision: 'deny', message: '🙂'.repeat(MAX_PLAN_NOTE_CHARS) }]) assert.equal(proxyAccepts(ok), true, JSON.stringify(ok));
  for (const bad of [{ decision: 'always' }, { decision: 'once', mode: 'bypassPermissions' }, { decision: 'once', mode: '' },
    { decision: 'deny', mode: 'default' }, { decision: 'once', message: 'x' }, { decision: 'deny', message: '' },
    { decision: 'deny', message: 'x'.repeat(MAX_PLAN_NOTE_CHARS + 1) }, { decision: 'once', extra: 1 }]) assert.equal(proxyAccepts(bad), false, JSON.stringify(bad));
});

test('every body the phone builds passes the backend proxy allowlist', async () => {
  const { t, bodies } = answerBodies();
  const modes = [undefined, 'default', 'acceptEdits'] as const;
  const messages = [undefined, '', '   ', 'Önce testi yaz', '  not  ', '🙂'.repeat(MAX_PLAN_NOTE_CHARS)];
  for (const decision of ['once', 'deny'] as const) {
    await t.decideApproval(config, 'ap1', decision);
    for (const mode of modes) for (const message of messages) {
      await t.decideApproval(config, 'ap1', decision, { ...(mode ? { mode } : {}), ...(message !== undefined ? { message } : {}) });
    }
  }
  assert.equal(bodies.length, 2 * (1 + modes.length * messages.length));
  for (const body of bodies as Record<string, unknown>[]) {
    assert.equal(proxyAccepts(body), true, JSON.stringify(body));
    // once + mode goes out, deny + message goes out; never the other pairing, never an empty note.
    if (body.decision === 'deny') assert.equal('mode' in body, false);
    if (body.decision === 'once') assert.equal('message' in body, false);
    if ('message' in body) assert.notEqual(String(body.message).trim(), '');
  }
  assert.ok(bodies.some((body) => (body as { mode?: string }).mode === 'acceptEdits'));
  assert.ok(bodies.some((body) => (body as { message?: string }).message === 'Önce testi yaz'));
});

test('a plan that is no longer waiting (404) is still an ApprovalGoneError', async () => {
  const t = createHttpChatTransport({ fetcher: (async () => new Response(null, { status: 404 })) as unknown as typeof fetch });
  await assert.rejects(t.decideApproval(config, 'ap1', 'once', { mode: 'default' }), (error) => error instanceof ApprovalGoneError);
});
