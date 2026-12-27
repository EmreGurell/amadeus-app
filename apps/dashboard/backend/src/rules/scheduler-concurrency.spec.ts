import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { Worker } from 'node:worker_threads';
import { createDb } from '../db/client';
import { ruleRuns, rules, tasks } from '../db/schema';
import { EventsService } from '../events/events.service';
import { RulesService } from './rules.service';

// Two independent SQLite connections pick the same due row before either
// proceeds; this covers the real stale-selection boundary between tick and
// processDue without inventing a second scheduler or replica leader.
it('fires a due rule once when two scheduler ticks select it concurrently', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'scheduler-race-'));
  const path = join(dir, 'test.db');
  const db = createDb(path);
  const service = new RulesService(db, new EventsService(db));
  const rule = service.create({ name: 'Race', enabled: true, trigger_kind: 'schedule',
    trigger_config: { type: 'interval', every_minutes: 5 }, timezone: 'UTC', prompt: 'check', mode: 'single' },
  new Date('2026-01-01T00:00:00Z'));
  const barrier = new SharedArrayBuffer(4);
  const code = `
    require('ts-node/register/transpile-only');
    const { parentPort, workerData } = require('node:worker_threads');
    const { createDb } = require(process.cwd() + '/src/db/client.ts');
    const { EventsService } = require(process.cwd() + '/src/events/events.service.ts');
    const { RulesService } = require(process.cwd() + '/src/rules/rules.service.ts');
    try {
      const db = createDb(workerData.path);
      const service = new RulesService(db, new EventsService(db));
      const original = service.processDue.bind(service);
      service.processDue = (id, now) => {
        const barrier = new Int32Array(workerData.barrier);
        Atomics.add(barrier, 0, 1); Atomics.notify(barrier, 0);
        while (Atomics.load(barrier, 0) < 2) {
          if (Atomics.wait(barrier, 0, 1, 5000) === 'timed-out') throw Error('barrier timed out');
        }
        return original(id, now);
      };
      service.tick(new Date('2026-01-01T00:05:00Z'));
      db.$client.close();
      parentPort.postMessage('done');
    } catch (error) { parentPort.postMessage({ error: String(error) }); }
  `;
  const run = () => new Promise<void>((resolve, reject) => {
    const worker = new Worker(code, { eval: true, workerData: { path, barrier } });
    worker.once('error', reject);
    worker.once('message', (message: unknown) => message === 'done' ? resolve() : reject(new Error(JSON.stringify(message))));
    worker.once('exit', (code) => { if (code !== 0) reject(new Error(`worker exit ${code}`)); });
  });
  try {
    await Promise.all([run(), run()]);
    expect(db.select().from(tasks).all()).toHaveLength(1);
    expect(db.select().from(ruleRuns).all()).toHaveLength(1);
    expect(db.select().from(rules).all().find((row) => row.id === rule.id)?.next_run_at?.toISOString())
      .toBe('2026-01-01T00:10:00.000Z');
  } finally {
    db.$client.close();
    rmSync(dir, { recursive: true, force: true });
  }
}, 30000);
