import assert from 'node:assert/strict';
import test from 'node:test';
import { findActiveUsageLimit, formatClock, formatCountdown, serverResumeCardModel, type ServerResumeView, type TranscriptItem } from '@amadeus/chat-core';
import { intent, LIMIT } from '../application/server-resume-test-kit.ts';
import { GONE_NOTE, MANUAL_NOTE, UNATTENDED_FROM_DESKTOP, usageLimitCardView } from './usage-limit-card-model.ts';

const NOW = Date.parse('2026-12-02T10:00:00Z');
const items = (partial = false): TranscriptItem[] => [
  { id: 'u1', kind: 'user', text: 'Raporu yaz' },
  ...(partial ? [{ id: `turn:${LIMIT}:2`, kind: 'tool' as const, tool: 'Bash' }] : []),
  { id: `turn:${LIMIT}:3`, kind: 'error', text: 'limit', code: 'usage_limit', errorClass: 'rate_limited', retryAt: '2026-12-02T11:00:00Z',
    retrySource: 'provider', limitWindow: 'five_hour', brand: 'claude', account: 'claude-2', hasFallback: false },
];
const limitOf = (partial = false) => findActiveUsageLimit(items(partial))!;
const view = (over: Record<string, unknown> = {}, extra: Partial<ServerResumeView> = {}): ServerResumeView => ({
  loaded: true, resume: intent({ status: 'armed', fired_turn_id: undefined, ...over }), unreachable: false, busy: false,
  awaitingApproval: false, ...extra,
});
const card = (input: Partial<Parameters<typeof usageLimitCardView>[0]> = {}) => usageLimitCardView({
  limit: limitOf(), live: true, observedAt: new Date(NOW), now: NOW, owns: false, canSend: true, ...input,
});

test('a server without the capability: the information and a manual retry, nothing scheduled', () => {
  const model = card();
  assert.equal(model.title, 'Claude kullanım limiti doldu');
  assert.equal(model.meta, '5 saatlik oturum limiti · Hesap: claude-2');
  assert.match(model.reset, /^Yenilenme: .*\(sağlayıcı bildirdi\)$/);
  assert.equal(model.fallback, 'Bütün uygun hesaplar limitte.');
  assert.deepEqual(model.retry, { label: 'Yeniden dene', kind: 'resend' });
  assert.equal(model.note, null);
  assert.equal(model.auto, undefined);
  assert.equal(model.manualNote, null);
  assert.deepEqual(card({ limit: limitOf(true) }).retry, { label: 'Devam et', kind: 'continue' });
  assert.equal(card({ canSend: false }).retry, undefined);
});

test('the state line is the desktop table for every status', () => {
  const statuses: Array<Record<string, unknown>> = [
    {}, { status: 'blocked' }, { status: 'blocked', asks_approval: false }, { status: 'firing' },
    { status: 'fired', fired_turn_id: 'turn-ap-00000000000000b2' }, { status: 'fired', reason: 'resume_hit_limit', fired_turn_id: 'turn-ap-00000000000000b2' },
    { status: 'failed', reason: 'chat_busy' }, { status: 'stale' }, { status: 'cancelled', reason: 'not_requested' },
    { status: 'cancelled', reason: 'cancelled' }, { status: 'cancelled', reason: 'new_turn_started' },
  ];
  for (const over of statuses) {
    const v = view(over);
    const desktop = serverResumeCardModel(v, NOW, { clock: formatClock, countdown: formatCountdown }, { followUp: false });
    const phone = card({ owns: true, server: { view: v } });
    assert.equal(phone.note, desktop.note, JSON.stringify(over));
    assert.deepEqual(phone.auto, desktop.auto);
  }
});

test('the unattended permission is never offered on the phone: it is the desktop\'s', () => {
  for (const status of ['armed', 'blocked']) {
    const phone = card({ owns: true, server: { view: view({ status, asks_approval: false }) } });
    assert.equal(phone.warning, UNATTENDED_FROM_DESKTOP);
    assert.equal('permission' in phone, false);
  }
  assert.equal(card({ owns: true, server: { view: view() } }).warning, null);
});

test('a sent turn the gateway no longer lists comes in through the desktop app', () => {
  const fired = view({ status: 'fired', fired_turn_id: 'turn-ap-00000000000000b2' });
  assert.equal(card({ owns: true, server: { view: fired, recovery: 'gone' } }).note, GONE_NOTE);
  assert.equal(card({ owns: true, server: { view: fired, recovery: 'attached' } }).note, 'Sunucu otomatik devam ettirdi');
});

test('on a server that owns it: the switch, the manual note, the late resume, the unreachable server', () => {
  const armed = card({ owns: true, server: { view: view() } });
  assert.deepEqual(armed.auto, { enabled: true, disabled: false });
  assert.equal(armed.manualNote, MANUAL_NOTE);
  assert.match(armed.note!, /sunucu otomatik devam ettirecek/);
  assert.deepEqual(card({ owns: true, server: { view: view({ status: 'stale' }) } }).retry, { label: 'Şimdi devam et', kind: 'resend' });
  const offline = card({ owns: true, server: { view: view({}, { unreachable: true }) } });
  assert.equal(offline.auto?.disabled, true);
  assert.match(offline.note!, /Sunucuya ulaşılamadı/);
  const reading = card({ owns: true, server: { view: { loaded: false, resume: null, unreachable: false, busy: false, awaitingApproval: false } } });
  assert.equal(reading.note, 'Sunucudaki otomatik devam durumu okunuyor');
});
