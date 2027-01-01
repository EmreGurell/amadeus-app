import assert from 'node:assert/strict';
import test from 'node:test';
import type { Automation, AutomationRun } from '../domain/automations.ts';
import { automationLine, dayAndTime, nextRunText, runResult, triggerText } from './automations-model.ts';

const now = new Date(2027, 0, 2, 12, 0).getTime();
const at = (...parts: [number, number, number, number, number]) => new Date(...parts).toISOString();
const rule = (over: Partial<Automation>): Automation => ({ id: 1, name: 'a', enabled: true, expired: false, trigger: { type: 'daily', at: '08:00' },
  prompt: '', agentId: null, brand: null, nextRunAt: at(2027, 0, 3, 8, 0), lastRunAt: null, ...over });
const run = (over: Partial<AutomationRun>): AutomationRun => ({ id: 1, firedAt: '', taskId: 1, outcome: 'created', taskStatus: 'done', taskError: null, detail: null, ...over });

test('days near today have names, others a date', () => {
  assert.equal(dayAndTime(at(2027, 0, 2, 8, 5), now), 'Bugün 08:05');
  assert.equal(dayAndTime(at(2027, 0, 1, 23, 0), now), 'Dün 23:00');
  assert.equal(dayAndTime(at(2026, 11, 30, 8, 0), now), '30 Ara 2026 08:00');
  assert.equal(dayAndTime(null, now), '—');
});

test('triggers read as on the desktop', () => {
  assert.equal(triggerText({ type: 'interval', everyMinutes: 120 }, now), 'Her 2 saatte');
  assert.equal(triggerText({ type: 'interval', everyMinutes: 45 }, now), 'Her 45 dakikada');
  assert.equal(triggerText({ type: 'weekly', days: ['mon', 'fri'], at: '17:00' }, now), 'Pzt, Cum 17:00');
});

test('a switched-off automation says so and has no next run', () => {
  assert.equal(automationLine(rule({ enabled: false }), now), 'Her gün 08:00 · Kapalı');
  assert.equal(nextRunText(rule({ enabled: false }), now), null);
  assert.equal(nextRunText(rule({}), now), 'Yarın 08:00');
  assert.equal(automationLine(rule({ expired: true }), now), 'Süresi doldu');
});

test('how a run went', () => {
  assert.equal(runResult(run({})).text, 'Tamamlandı');
  assert.deepEqual(runResult(run({ taskStatus: 'running' })), { text: 'Çalışıyor', failed: false, going: true });
  assert.deepEqual(runResult(run({ taskStatus: 'error', taskError: 'bağlantı koptu' })), { text: 'Hata · bağlantı koptu', failed: true, going: false });
  assert.equal(runResult(run({ outcome: 'skipped', taskStatus: null, detail: { reason: 'missed_tolerance' } })).text, 'Atlandı · O saatte bilgisayar ya da uygulama kapalıydı');
  assert.equal(runResult(run({ taskStatus: 'error', taskError: 'cancelled: x' })).failed, false);
  assert.equal(runResult(run({ detail: { delivery: [{ type: 'connector', status: 'failed' }] } })).failed, true);
});
