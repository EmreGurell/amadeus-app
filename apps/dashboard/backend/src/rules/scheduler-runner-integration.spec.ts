import { execFile } from 'node:child_process';
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import { resolve } from 'node:path';
import { promisify } from 'node:util';
import { createDb } from '../db/client';
import { agents, ruleRuns, tasks } from '../db/schema';
import { EventsService } from '../events/events.service';
import { TasksService } from '../tasks/tasks.service';
import { RulesService } from './rules.service';

const execFileAsync = promisify(execFile);

// Requires the Go toolchain and a loopback listener; run explicitly in integration environments.
const integration = process.env.AMADEUS_S7_NATIVE_INTEGRATION === '1' ? it : it.skip;
integration('schedules a server task which a real Go runner claims and reports', async () => {
  const db = createDb(':memory:');
  const events = new EventsService(db);
  const rules = new RulesService(db, events);
  const tasksService = new TasksService(db, events, { read: () => null, save: () => {}, clear: () => {} } as never, rules);
  const now = new Date('2026-01-01T00:00:00Z');
  db.insert(agents).values({ id: 'fixture-agent', name: 'Fixture', persona: 'p', task: 't',
    brand: 'claude', created_at: now, updated_at: now }).run();
  rules.create({ name: 'Fixture', enabled: true, trigger_kind: 'schedule',
    trigger_config: { type: 'interval', every_minutes: 5 }, timezone: 'UTC', prompt: 'work',
    mode: 'single', requested_agent_id: 'fixture-agent', runner: 'server' }, now);
  rules.tick(new Date('2026-01-01T00:05:00Z'));
  const task = db.select().from(tasks).get();
  expect(task?.runner).toBe('server');
  let completed = false;
  const server = createServer((req: IncomingMessage, res: ServerResponse) => {
    if (req.url === '/fixture/status') { res.writeHead(completed ? 200 : 204).end(); return; }
    if (req.headers.authorization !== 'Bearer synthetic-token') { res.writeHead(401).end(); return; }
    let body = '';
    req.on('data', (chunk: Buffer) => { body += chunk.toString(); });
    req.on('end', () => {
      try {
        const data = JSON.parse(body || '{}');
        let result: unknown;
        if (req.method === 'POST' && req.url === '/tasks/claim') {
          result = tasksService.claim(data);
          if (!result) { res.writeHead(204).end(); return; }
        } else if (req.method === 'PATCH' && req.url === `/tasks/${task!.id}`) {
          result = tasksService.patch(task!.id, data);
          if (data.status === 'done') completed = true;
        } else { res.writeHead(404).end(); return; }
        res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(result));
      } catch { res.writeHead(500).end(); }
    });
  });
  await new Promise<void>((resolveListen, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolveListen);
  });
  const address = server.address();
  if (!address || typeof address === 'string') throw new Error('fixture listener failed');
  try {
    await execFileAsync('go', ['test', './internal/taskrunner', '-run', '^TestS7NativeSchedulerRunnerFixture$', '-count=1'], {
      cwd: resolve(process.cwd(), '../../..'), timeout: 30000,
      env: { ...process.env, AMADEUS_S7_FIXTURE_URL: `http://127.0.0.1:${address.port}` },
    });
    expect(completed).toBe(true);
    expect(db.select().from(ruleRuns).all()).toHaveLength(1);
    expect(db.select().from(tasks).get()).toMatchObject({ status: 'paused', output: 'synthetic result', runner_id: 'fixture-runner' });
  } finally {
    await new Promise<void>((resolveClose) => server.close(() => resolveClose()));
    db.$client.close();
  }
}, 40000);
