import assert from 'node:assert/strict';
import test, { mock } from 'node:test';
import { AFTER_FIRE_POLL_MS, AFTER_FIRE_POLLS, ARMED_MAX_WAIT_MS, FIRE_SETTLE_MS, MISSING_POLL_MS, type ServerResume, type ServerResumeAnswer } from '@amadeus/chat-core';
import { createServerResumeCard, RECOVERY_RETRY_MS, RECOVERY_TRIES, type ServerResumeCardState } from './server-resume-card.ts';
import type { RecoveryOutcome } from './recover-server-resume.ts';
import { intent, LIMIT } from './server-resume-test-kit.ts';

const T0 = Date.parse('2026-12-02T10:00:00Z');
// Promise callbacks only; the fake clock does not move them.
const settle = async () => { for (let i = 0; i < 30; i += 1) await Promise.resolve(); };

function harness(options: {
  list?: () => Promise<ServerResume[]>;
  update?: (id: string, body: { enabled: boolean; revision: number }) => Promise<ServerResumeAnswer>;
  recover?: (resume: ServerResume) => Promise<RecoveryOutcome>;
  live?: boolean;
} = {}) {
  let reads = 0;
  const updates: { id: string; body: Record<string, unknown> }[] = [];
  const recovers: string[] = [];
  const states: ServerResumeCardState[] = [];
  const card = createServerResumeCard({
    limitTurnId: LIMIT, live: options.live ?? true, now: () => Date.now(),
    list: () => { reads += 1; return options.list ? options.list() : Promise.resolve([]); },
    update: (id, body) => { updates.push({ id, body }); return options.update ? options.update(id, body) : Promise.resolve({ ok: false, status: 0, code: 'unreachable' }); },
    turns: async () => [],
    recover: (resume) => { recovers.push(resume.firedTurnId ?? ''); return options.recover ? options.recover(resume) : Promise.resolve('attached'); },
    onChange: (state) => states.push(state),
  });
  return { card, reads: () => reads, updates, recovers, states, last: () => states.at(-1)! };
}

function withClock(fn: () => Promise<void>) {
  return async () => {
    mock.timers.enable({ apis: ['setTimeout', 'Date'], now: T0 });
    try { await fn(); } finally { mock.timers.reset(); }
  };
}

test('right after a limit: a few quick reads while the intent is not there yet, then it waits', withClock(async () => {
  const h = harness();
  h.card.start();
  await settle();
  assert.equal(h.reads(), 1);
  for (const delay of MISSING_POLL_MS) { mock.timers.tick(delay); await settle(); }
  assert.equal(h.reads(), 1 + MISSING_POLL_MS.length);
  mock.timers.tick(60 * 60_000);
  await settle();
  assert.equal(h.reads(), 1 + MISSING_POLL_MS.length);
  h.card.stop();
}));

test('a limit from history is read once, not polled', withClock(async () => {
  const h = harness({ live: false });
  h.card.start();
  await settle();
  mock.timers.tick(60_000);
  await settle();
  assert.equal(h.reads(), 1);
  h.card.stop();
}));

test('armed: read at the fire time (+2 s), at most every 10 minutes, bounded after it; stop leaves nothing', withClock(async () => {
  const fireAt = T0 + 30 * 60_000;
  let status = 'armed';
  const h = harness({ list: async () => [intent({ status, fire_at: new Date(fireAt).toISOString(), fired_turn_id: undefined })] });
  h.card.start();
  await settle();
  assert.equal(h.reads(), 1);
  mock.timers.tick(ARMED_MAX_WAIT_MS - 1);
  await settle();
  assert.equal(h.reads(), 1);
  mock.timers.tick(1);
  await settle();
  assert.equal(h.reads(), 2);
  mock.timers.tick(fireAt - Date.now() + FIRE_SETTLE_MS);
  await settle();
  const atFire = h.reads();
  for (let i = 0; i < AFTER_FIRE_POLLS + 5; i += 1) { mock.timers.tick(AFTER_FIRE_POLL_MS); await settle(); }
  // The read at the fire time is the first of the bounded ones.
  assert.equal(h.reads(), atFire + AFTER_FIRE_POLLS - 1);
  status = 'fired';
  h.card.focus();
  await settle();
  const total = h.reads();
  h.card.stop();
  mock.timers.tick(24 * 60 * 60_000);
  await settle();
  assert.equal(h.reads(), total);
}));

test('the switch sends only enabled and the revision; a revision conflict refreshes without an error', withClock(async () => {
  const current = intent({ status: 'armed', fired_turn_id: undefined, revision: 4 });
  const newer = intent({ status: 'cancelled', reason: 'cancelled', fired_turn_id: undefined, revision: 6 });
  const h = harness({ list: async () => [current],
    update: async () => ({ ok: false, status: 409, code: 'revision_mismatch', resume: newer }) });
  h.card.start();
  await settle();
  h.card.setEnabled(false);
  await settle();
  assert.deepEqual(h.updates, [{ id: LIMIT, body: { enabled: false, revision: 4 } }]);
  assert.equal(JSON.stringify(h.updates).includes('unattended'), false);
  assert.equal(h.last().view.resume?.revision, 6);
  assert.equal(h.last().view.refusal, undefined);
  assert.equal(h.last().view.busy, false);
  h.card.stop();
}));

test('a refused change is said in plain words; an unreachable server keeps the last state', withClock(async () => {
  let fail = false;
  const current = intent({ status: 'armed', fired_turn_id: undefined });
  const h = harness({ list: async () => { if (fail) throw new Error('offline'); return [current]; },
    update: async () => ({ ok: false, status: 409, code: 'resume_obsolete' }) });
  h.card.start();
  await settle();
  h.card.setEnabled(true);
  await settle();
  assert.equal(h.last().view.refusal, 'Sohbete bu limitten sonra yeni mesaj yazıldı; bu otomatik devam açılamaz');
  fail = true;
  h.card.focus();
  await settle();
  assert.equal(h.last().view.unreachable, true);
  assert.equal(h.last().view.resume?.status, 'armed');
  h.card.stop();
}));

test('an update that cannot reach the server says so and keeps the switch where it was', withClock(async () => {
  const h = harness({ list: async () => [intent({ status: 'armed', fired_turn_id: undefined })],
    update: () => Promise.reject(new Error('offline')) });
  h.card.start();
  await settle();
  h.card.setEnabled(false);
  await settle();
  assert.equal(h.last().view.refusal, 'Sunucuya ulaşılamadı');
  assert.equal(h.last().view.resume?.status, 'armed');
  h.card.stop();
}));

test('fired: the sent turn is brought in once; a busy chat is tried again a few times, then left', withClock(async () => {
  const h = harness({ list: async () => [intent()], recover: async () => 'busy' });
  h.card.start();
  await settle();
  assert.equal(h.recovers.length, 1);
  h.card.focus();
  await settle();
  assert.equal(h.recovers.length, 1);
  for (let i = 0; i < RECOVERY_TRIES + 2; i += 1) { mock.timers.tick(RECOVERY_RETRY_MS); await settle(); }
  assert.equal(h.recovers.length, RECOVERY_TRIES);
  h.card.stop();
}));

test('a turn the gateway no longer lists is told to the card; stop cancels a pending retry', withClock(async () => {
  const gone = harness({ list: async () => [intent()], recover: async () => 'gone' });
  gone.card.start();
  await settle();
  assert.equal(gone.last().recovery, 'gone');
  gone.card.stop();
  const busy = harness({ list: async () => [intent()], recover: async () => 'busy' });
  busy.card.start();
  await settle();
  busy.card.stop();
  mock.timers.tick(RECOVERY_RETRY_MS * 10);
  await settle();
  assert.equal(busy.recovers.length, 1);
}));
