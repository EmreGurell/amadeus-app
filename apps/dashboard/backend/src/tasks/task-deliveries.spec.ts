import { HttpException, type INestApplication } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { Test } from '@nestjs/testing';
import { eq } from 'drizzle-orm';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import request from 'supertest';
import type { App } from 'supertest/types';
import { ChatService } from '../chat/chat.service';
import { createDb, type DrizzleDb } from '../db/client';
import {
  agents,
  chatMessages,
  chatSessions,
  routineNoticeLog,
  ruleRuns,
  rules,
  tasks,
  type RoutineDeliveryTarget,
} from '../db/schema';
import { AuthService } from '../auth/auth.service';
import { REVIEWER_ROUTE, type RequestIdentity } from '../devices/auth-identity';
import { DevicesService } from '../devices/devices.service';
import { EventsService } from '../events/events.service';
import { RulesService } from '../rules/rules.service';
import { TasksAuthGuard } from './tasks-auth.guard';
import { TasksController } from './tasks.controller';
import { TASK_LEASE_MS, TasksService } from './tasks.service';

const T0 = new Date('2026-12-10T09:00:00.000Z');
const minutes = (count: number) => new Date(T0.getTime() + count * 60_000);
// By number, so this file holds no character a reader cannot see.
const [ZWSP, RLO, BOM, LINE_SEPARATOR] = [0x200b, 0x202e, 0xfeff, 0x2028].map((code) => String.fromCodePoint(code));
const tokenStore = { read: () => null, save: () => {}, clear: () => {} } as never;
const GATEWAY: RequestIdentity = { kind: 'device', id: 'fixture-gateway', name: 'Gateway' };

// Every test runs on its own in-memory database.
describe('task deliveries: an automation notice before the review', () => {
  let db: DrizzleDb;
  let events: EventsService;
  let rulesService: RulesService;
  let service: TasksService;
  let chat: ChatService;
  let keys = 0;

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    rulesService = new RulesService(db, events);
    service = new TasksService(db, events, tokenStore, rulesService);
    chat = new ChatService(db, events);
    db.insert(agents).values({ id: 'fixture', name: 'Fixture', persona: 'p', task: 't', brand: 'claude', created_at: T0, updated_at: T0 }).run();
  });
  afterEach(() => db.$client.close());

  const createRule = (targets: RoutineDeliveryTarget[] = [{ type: 'agent_chat' }], name = 'Sabah özeti') =>
    rulesService.create({
      name,
      enabled: true,
      trigger_kind: 'schedule',
      trigger_config: { type: 'interval', every_minutes: 5 },
      prompt: 'özetle',
      mode: 'single',
      requested_agent_id: 'fixture',
      runner: 'server',
      delivery_targets: targets,
      timezone: 'UTC',
    }, T0);

  const fire = (ruleId: number) => {
    const { run, task } = rulesService.runNow(ruleId, `key-${++keys}`, 'test');
    return { runId: run.id, taskId: task!.id };
  };
  const claim = (runner = 'runner-1', now = T0) =>
    service.claim({ runner_id: runner, runner_label: runner, runner: 'server' }, now, GATEWAY);
  const deliver = (taskId: number, body: unknown, now = new Date()) => service.deliver(taskId, body, GATEWAY, now);
  const start = (ruleId = createRule().id, now = T0) => {
    const ids = fire(ruleId);
    expect(claim('runner-1', now)?.id).toBe(ids.taskId);
    return { ruleId, ...ids };
  };
  const notice = (over: Record<string, unknown> = {}) => ({
    runner_id: 'runner-1', id: 'ntc_00000001', type: 'notice', message: 'Yarısı bitti', ...over,
  });
  const noticeId = (index: number) => `ntc_${String(index).padStart(8, '0')}`;
  const finish = (taskId: number, output: string, accepted: boolean) => {
    const reported = service.patch(taskId, { status: 'done', output, runner_id: 'runner-1' });
    return service.review(taskId, { accepted, evidence: 'reviewed', expected_updated_at: reported.updated_at.toISOString() });
  };
  const refusal = (call: () => unknown): { status: number; body: Record<string, unknown> } => {
    try {
      call();
    } catch (error) {
      if (!(error instanceof HttpException)) throw error;
      const body = error.getResponse();
      return { status: error.getStatus(), body: typeof body === 'string' ? { message: body } : body as Record<string, unknown> };
    }
    throw new Error('beklenen ret gelmedi');
  };
  const sessions = () => db.select().from(chatSessions).all();
  const rows = () => db.select().from(chatMessages).orderBy(chatMessages.seq).all();
  const delivery = (runId: number) => db.select().from(ruleRuns).where(eq(ruleRuns.id, runId)).get()!.detail!.delivery;

  it('opens the result chat with the first notice and writes the row clients read', () => {
    const { ruleId, runId, taskId } = start();
    const head = events.head();
    const receipt = deliver(taskId, notice({ title: 'Durum', at: '2026-12-10T12:00:00+03:00' }), T0);

    expect(sessions()).toEqual([expect.objectContaining({
      cli_session_id: `routine-result:${runId}`, title: `Otomasyon sonucu #${runId}`, agent_id: 'fixture', brand: 'claude',
    })]);
    const sessionId = sessions()[0].id;
    expect(receipt).toEqual({ id: 'ntc_00000001', chat_session_id: sessionId, message_id: `routine-notice:${runId}:ntc_00000001` });
    expect(chat.getMessages(sessionId)).toEqual([{
      id: receipt.message_id, kind: 'user_notice', text: 'Yarısı bitti', tool: null,
      input: { notice_id: 'ntc_00000001', title: 'Durum', at: '2026-12-10T09:00:00.000Z', source: { kind: 'automation', id: ruleId, name: 'Sabah özeti' } },
      output: null, is_error: null, cost_usd: null, input_tokens: null, output_tokens: null,
    }]);
    deliver(taskId, notice({ id: 'ntc_00000002' }), T0);
    expect(events.since(head).events.map((event) => [event.collection, event.entity_id, event.kind])).toEqual([
      ['chat_sessions', String(sessionId), 'created'],
      ['chat_sessions', String(sessionId), 'updated'],
    ]);
    // The result is still behind the review.
    expect(delivery(runId)).toEqual([{ type: 'agent_chat', status: 'pending_result' }]);
  });

  it('uses the server clock and no title when the runner sends neither', () => {
    const { taskId } = start();
    deliver(taskId, notice(), minutes(3));
    expect(JSON.parse(rows()[0].input!)).toEqual({
      notice_id: 'ntc_00000001', at: minutes(3).toISOString(), source: expect.objectContaining({ kind: 'automation' }),
    });
  });

  it('writes one row for a repeated id and repeats the answer', () => {
    const { taskId } = start();
    const first = deliver(taskId, notice(), T0);
    const head = events.head();
    expect(deliver(taskId, notice({ message: 'başka metin' }), minutes(1))).toEqual(first);
    expect(rows().map((row) => row.text)).toEqual(['Yarısı bitti']);
    expect(events.head()).toBe(head);
    // The lost answer can be asked for again after the run has ended, by its own runner only.
    finish(taskId, 'sonuç', true);
    expect(deliver(taskId, notice(), minutes(2))).toEqual(first);
    expect(refusal(() => deliver(taskId, notice({ runner_id: 'runner-2' }), minutes(2)))).toMatchObject({ status: 409, body: { code: 'task_not_owned' } });
    expect(rows()).toHaveLength(2);
  });

  it('keeps the same id of two runs apart', () => {
    const rule = createRule();
    const first = start(rule.id);
    const second = start(rule.id);
    deliver(first.taskId, notice(), T0);
    deliver(second.taskId, notice(), T0);
    expect(sessions()).toHaveLength(2);
    expect(new Set(rows().map((row) => row.stable_id)).size).toBe(2);
  });

  it('refuses another runner, an unclaimed task and a finished one', () => {
    const { taskId } = start();
    for (const runner of ['runner-2', undefined]) {
      expect(refusal(() => deliver(taskId, notice({ runner_id: runner }), T0))).toMatchObject({ status: 409, body: { code: 'task_not_owned' } });
    }
    const pending = fire(createRule().id);
    expect(refusal(() => deliver(pending.taskId, notice(), T0))).toMatchObject({ status: 409, body: { code: 'task_not_running' } });
    expect(refusal(() => deliver(pending.taskId, notice({ runner_id: undefined }), T0))).toMatchObject({ status: 409, body: { code: 'task_not_running' } });

    service.patch(taskId, { status: 'done', output: 'sonuç', runner_id: 'runner-1' });
    expect(refusal(() => deliver(taskId, notice(), T0))).toMatchObject({ status: 409, body: { code: 'task_not_running' } });
    expect(refusal(() => deliver(9999, notice(), T0)).status).toBe(404);
    expect(sessions()).toEqual([]);
    expect(rows()).toEqual([]);
  });

  it('refuses a notice after the lease was given up', () => {
    const { taskId } = start();
    claim('runner-2', new Date(T0.getTime() + TASK_LEASE_MS + 1_000));
    expect(refusal(() => deliver(taskId, notice(), minutes(6)))).toMatchObject({ status: 409, body: { code: 'task_not_running' } });
  });

  it('refuses a run whose results do not go to a chat', () => {
    const { taskId } = start(createRule([]).id);
    expect(refusal(() => deliver(taskId, notice(), T0))).toMatchObject({ status: 409, body: { code: 'delivery_target_not_chat' } });
    const plain = service.create({ prompt: 'elle', runner: 'server' });
    expect(claim()?.id).toBe(plain.id);
    expect(refusal(() => deliver(plain.id, notice(), T0))).toMatchObject({ status: 409, body: { code: 'delivery_target_not_chat' } });
    expect(sessions()).toEqual([]);
  });

  it('follows the target the run was fired with, not a later edit of the rule', () => {
    const { ruleId, taskId } = start();
    db.update(rules).set({ delivery_targets: [] }).where(eq(rules.id, ruleId)).run();
    expect(deliver(taskId, notice(), T0).id).toBe('ntc_00000001');
  });

  it.each([
    ['no object', null],
    ['an unknown type', notice({ type: 'file' })],
    ['no type', notice({ type: undefined })],
    ['a short id', notice({ id: 'abc' })],
    ['a long id', notice({ id: 'a'.repeat(65) })],
    ['an id with other characters', notice({ id: 'ntc:00000001' })],
    ['an id with a line end', notice({ id: 'ntc_00000001\n' })],
    ['no message', notice({ message: undefined })],
    ['a message that is not a string', notice({ message: 5 })],
    ['a blank message', notice({ message: ' \n\t ' })],
    ['a message of invisible characters', notice({ message: `${ZWSP}${RLO}${BOM}\x07\xad` })],
    ['a message over 200 code points', notice({ message: '😀'.repeat(201) })],
    ['a title over 60 code points', notice({ title: 'a'.repeat(61) })],
    ['a title that is not a string', notice({ title: {} })],
    ['a time that is not one', notice({ at: 'dün' })],
    ['an impossible time', notice({ at: '2026-13-10T09:00:00Z' })],
  ])('answers 400 to %s', (_name, body) => {
    const { taskId } = start();
    expect(refusal(() => deliver(taskId, body, T0)).status).toBe(400);
    expect(sessions()).toEqual([]);
  });

  it('cleans the text to one visible line and counts after it', () => {
    const { taskId } = start();
    deliver(taskId, notice({
      message: ` ilk\r\n\r\nikinci${LINE_SEPARATOR}üçüncü${RLO}${ZWSP}\x00 ${'😀'.repeat(179)}${ZWSP} `, title: ` Du${ZWSP}rum\n1 `,
    }), T0);
    deliver(taskId, notice({ id: 'ntc_00000002', title: ZWSP, message: '😀'.repeat(200) }), T0);
    expect(rows()[0].text).toBe(`ilk ikinci üçüncü ${'😀'.repeat(179)}`);
    expect(JSON.parse(rows()[0].input!).title).toBe('Durum 1');
    expect(rows()[1].text).toBe('😀'.repeat(200));
    expect(JSON.parse(rows()[1].input!)).not.toHaveProperty('title');
  });

  it('adds the accepted result to the chat the notices opened, after them', () => {
    const { runId, taskId } = start();
    deliver(taskId, notice(), T0);
    const { chat_session_id: sessionId } = deliver(taskId, notice({ id: 'ntc_00000002', message: 'Bitti' }), T0);
    const before = chat.getMessages(sessionId);
    const head = events.head();
    finish(taskId, 'sonuç', true);

    expect(sessions()).toHaveLength(1);
    expect(rows().map((row) => [row.seq, row.kind, row.text, row.stable_id])).toEqual([
      [0, 'user_notice', 'Yarısı bitti', `routine-notice:${runId}:ntc_00000001`],
      [1, 'user_notice', 'Bitti', `routine-notice:${runId}:ntc_00000002`],
      [2, 'text', 'sonuç', `routine-result:${runId}`],
    ]);
    expect(chat.getMessages(sessionId).slice(0, 2)).toEqual(before);
    expect(delivery(runId)).toEqual([{ type: 'agent_chat', status: 'sent', chat_session_id: sessionId }]);
    expect(events.since(head).events.filter((event) => event.collection === 'chat_sessions').map((event) => event.kind)).toEqual(['updated']);

    rulesService.deliverPendingAgentChats();
    expect(rows()).toHaveLength(3);
  });

  it('opens a new chat for the result when the person deleted the notices', () => {
    const { runId, taskId } = start();
    const { chat_session_id: deleted } = deliver(taskId, notice(), T0);
    chat.remove(deleted);
    finish(taskId, 'sonuç', true);
    expect(sessions()).toHaveLength(1);
    expect(sessions()[0].id).not.toBe(deleted);
    expect(rows().map((row) => row.text)).toEqual(['sonuç']);
    expect(delivery(runId)).toEqual([{ type: 'agent_chat', status: 'sent', chat_session_id: sessions()[0].id }]);
  });

  it('does not write into a chat that is not this run’s', () => {
    const { runId, taskId } = start();
    db.insert(chatSessions).values({ cli_session_id: `routine-result:${runId}`, brand: 'codex', title: 'unrelated', created_at: T0 }).run();
    expect(refusal(() => deliver(taskId, notice(), T0))).toMatchObject({ status: 409, body: { code: 'result_session_conflict' } });
    expect(rows()).toEqual([]);
  });

  it.each([
    ['a rejected result', (taskId: number) => finish(taskId, 'sonuç', false)],
    ['a failed run', (taskId: number) => service.patch(taskId, { status: 'error', error_message: 'patladı', runner_id: 'runner-1' })],
    ['an empty result', (taskId: number) => finish(taskId, '', true)],
  ])('keeps the notices and adds nothing after %s', (_name, end) => {
    const { taskId } = start();
    deliver(taskId, notice(), T0);
    end(taskId);
    rulesService.deliverPendingAgentChats();
    expect(sessions()).toHaveLength(1);
    expect(rows().map((row) => row.kind)).toEqual(['user_notice']);
  });

  it('takes 5 notices of one run, also when the person deletes the chat', () => {
    const { taskId } = start();
    for (let index = 0; index < 5; index += 1) deliver(taskId, notice({ id: noticeId(index) }), minutes(index));
    expect(refusal(() => deliver(taskId, notice({ id: noticeId(5) }), minutes(180)))).toMatchObject({
      status: 429, body: { code: 'run_notice_limit', limit: 5, message: expect.any(String) },
    });
    // A repeat is not a new notice.
    expect(deliver(taskId, notice({ id: noticeId(4) }), minutes(180)).id).toBe(noticeId(4));
    chat.remove(sessions()[0].id);
    expect(refusal(() => deliver(taskId, notice({ id: noticeId(6) }), minutes(180))).status).toBe(429);
    expect(sessions()).toEqual([]);
  });

  it('takes 12 notices of one rule in any hour, whichever runner sends them', () => {
    const rule = createRule();
    const runs = [start(rule.id), start(rule.id), start(rule.id)];
    db.update(tasks).set({ runner_id: 'runner-2' }).where(eq(tasks.id, runs[1].taskId)).run();
    const send = (index: number, at: Date, body: Record<string, unknown> = {}) => {
      const run = Math.floor(index / 5);
      return deliver(runs[run].taskId, notice({ id: noticeId(index), runner_id: run === 1 ? 'runner-2' : 'runner-1', ...body }), at);
    };
    for (let index = 0; index < 12; index += 1) send(index, minutes(index));
    // The runner's own clock does not move the window.
    expect(refusal(() => send(12, minutes(59), { at: '2020-01-01T00:00:00Z' }))).toMatchObject({
      status: 429, body: { code: 'rule_notice_limit', limit: 12, retry_after_seconds: 60 },
    });
    // Another rule has its own count.
    const other = start(createRule([{ type: 'agent_chat' }], 'Başka').id);
    deliver(other.taskId, notice(), minutes(59));
    send(12, minutes(60));
    expect(refusal(() => send(13, minutes(60))).status).toBe(429);
  });

  it('takes 30 notices of all rules in any hour, also when a rule is deleted and made again', () => {
    let index = 0;
    const send = (taskId: number, at: Date) => deliver(taskId, notice({ id: noticeId(index++) }), at);
    // As many runs as the notices need; the last one still has room.
    const burst = (ruleId: number, count: number, at: Date) => {
      let taskId = 0;
      for (let sent = 0; sent < count; sent += 1) {
        if (sent % 5 === 0) ({ taskId } = start(ruleId, at));
        send(taskId, at);
      }
      return taskId;
    };
    for (const at of [T0, minutes(10)]) {
      const rule = createRule();
      const last = burst(rule.id, 12, at);
      expect(refusal(() => send(last, at))).toMatchObject({ status: 429, body: { code: 'rule_notice_limit', limit: 12 } });
      for (const session of sessions()) chat.remove(session.id);
      rulesService.remove(rule.id);
    }
    const last = burst(createRule().id, 6, minutes(20));
    expect(refusal(() => send(last, minutes(20)))).toMatchObject({
      status: 429, body: { code: 'owner_notice_limit', limit: 30, retry_after_seconds: 40 * 60, message: expect.any(String) },
    });
    // Another rule does not help; the first twelve leaving the hour does.
    const other = start(createRule([{ type: 'agent_chat' }], 'Başka').id, minutes(21));
    expect(refusal(() => send(other.taskId, minutes(59))).status).toBe(429);
    send(other.taskId, minutes(60));
  });

  it('drops counted notices after a day', () => {
    const rule = createRule();
    const logged = () => db.select().from(routineNoticeLog).all().map((row) => [row.rule_id, row.at.getTime()]);
    const first = start(rule.id);
    deliver(first.taskId, notice(), T0);
    const second = start(rule.id, minutes(24 * 60));
    deliver(second.taskId, notice(), minutes(24 * 60));
    expect(logged()).toEqual([[rule.id, T0.getTime()], [rule.id, minutes(24 * 60).getTime()]]);
    deliver(second.taskId, notice({ id: noticeId(2) }), minutes(24 * 60 + 1));
    expect(logged()).toEqual([[rule.id, minutes(24 * 60).getTime()], [rule.id, minutes(24 * 60 + 1).getTime()]]);
  });

  it('keeps the rule’s name in the notice clean and at most 80 code points', () => {
    const { taskId } = start(createRule([{ type: 'agent_chat' }], `Ad${RLO}\n${'😀'.repeat(100)}`).id);
    deliver(taskId, notice(), T0);
    expect((JSON.parse(rows()[0].input!) as { source: { name: string } }).source.name).toBe(`Ad ${'😀'.repeat(77)}`);
  });

  it('shares the count and the ids between two connections', () => {
    const directory = mkdtempSync(join(tmpdir(), 'amadeus-notices-'));
    const file = join(directory, 'fixture.db');
    const connections = [createDb(file), createDb(file)];
    try {
      const [first, second] = connections.map((connection) => {
        const log = new EventsService(connection);
        const ruleService = new RulesService(connection, log);
        return new TasksService(connection, log, tokenStore, ruleService);
      });
      const at = new Date();
      const rule = connections[0].insert(rules).values({
        name: 'Ortak', trigger_kind: 'schedule', trigger_config: {}, prompt: 'p', timezone: 'UTC', created_at: at, updated_at: at,
      }).returning().get();
      const task = connections[0].insert(tasks).values({
        prompt: 'p', session_id: 's', status: 'running', runner_id: 'runner-1', runner_identity: 'device:fixture-gateway', created_at: at, updated_at: at,
      }).returning().get();
      connections[0].insert(ruleRuns).values({
        rule_id: rule.id, task_id: task.id, fired_at: at, origin: 'manual', outcome: 'created',
        detail: { delivery: [{ type: 'agent_chat', status: 'pending_result' }], delivery_agent: { agent_id: 'fixture', brand: 'claude', project_id: null, mode: 'single', model: null } },
      }).run();
      const receipt = first.deliver(task.id, notice(), GATEWAY, T0);
      expect(second.deliver(task.id, notice(), GATEWAY, T0)).toEqual(receipt);
      for (let index = 2; index < 6; index += 1) (index % 2 ? first : second).deliver(task.id, notice({ id: noticeId(index) }), GATEWAY, T0);
      expect(refusal(() => second.deliver(task.id, notice({ id: noticeId(9) }), GATEWAY, T0)).status).toBe(429);
      expect(connections[1].select().from(chatMessages).all()).toHaveLength(5);
    } finally {
      for (const connection of connections) connection.$client.close();
      rmSync(directory, { recursive: true, force: true });
    }
  });

  it('tells the runner at claim whether the run may send notices', () => {
    const chatRule = createRule();
    fire(chatRule.id);
    const claimed = claim()!;
    expect(claimed).toMatchObject({ rule_id: chatRule.id, notify: { allowed: true } });
    expect(claimed).toEqual({ ...service.get(claimed.id), rule_id: chatRule.id, notify: { allowed: true } });

    const silentRule = createRule([]);
    fire(silentRule.id);
    expect(claim()).toMatchObject({ rule_id: silentRule.id, notify: { allowed: false, reason: 'delivery_target_not_chat' } });

    service.create({ prompt: 'elle', runner: 'server' });
    expect(claim()).toMatchObject({ rule_id: null, notify: { allowed: false, reason: 'delivery_target_not_chat' } });
    expect(claim()).toBeUndefined();
  });

  it('does not lose a claimed task to a broken run record', () => {
    const { taskId } = fire(createRule().id);
    db.$client.prepare("update rule_runs set detail = '{'").run();
    expect(claim()).toMatchObject({ id: taskId, status: 'running', notify: { allowed: false, reason: 'delivery_target_unavailable' } });
  });

  describe('over HTTP, behind the real guard', () => {
    const SERVICE_TOKEN = 'fixture-service-credential';
    let app: INestApplication<App>;
    let devices: DevicesService;
    let owner: string;
    let gateway: string;
    beforeEach(async () => {
      process.env.AMADEUS_TASKS_TOKEN = SERVICE_TOKEN;
      delete process.env.AMADEUS_LEGACY_TOKEN;
      devices = new DevicesService(db);
      const auth = new AuthService(db);
      owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
      gateway = pair('other');
      const module = await Test.createTestingModule({
        controllers: [TasksController],
        providers: [
          { provide: TasksService, useValue: service },
          { provide: DevicesService, useValue: devices },
          { provide: AuthService, useValue: auth },
          { provide: APP_GUARD, useClass: TasksAuthGuard },
        ],
      }).compile();
      module.useLogger(false);
      app = module.createNestApplication();
      await app.listen(0, '127.0.0.1');
    });
    afterEach(async () => {
      delete process.env.AMADEUS_TASKS_TOKEN;
      await app.close();
    });

    const pair = (platform: string) =>
      devices.enroll({ code: devices.createEnrollment().code, name: platform, platform }).token;
    const send = (taskId: number, bearer: string, body: Record<string, unknown>) =>
      request(app.getHttpServer()).post(`/tasks/${taskId}/deliveries`).set('Authorization', `Bearer ${bearer}`).send(body);
    const startAs = async (bearer: string) => {
      const { taskId } = fire(createRule().id);
      const claimed = await request(app.getHttpServer()).post('/tasks/claim').set('Authorization', `Bearer ${bearer}`)
        .send({ runner_id: 'runner-1', runner_label: 'runner-1', runner: 'server' }).expect(200);
      expect((claimed.body as { id: number }).id).toBe(taskId);
      return taskId;
    };

    it('refuses every caller but the device that claimed the task, whatever runner_id says', async () => {
      const taskId = await startAs(gateway);
      await request(app.getHttpServer()).post(`/tasks/${taskId}/deliveries`).send(notice()).expect(401);
      for (const bearer of [pair('ios'), pair('desktop'), pair('other'), SERVICE_TOKEN]) {
        expect((await send(taskId, bearer, notice()).expect(403)).body).toMatchObject({ statusCode: 403, code: 'runner_identity_mismatch' });
      }
      expect((await send(taskId, owner, notice()).expect(403)).body).toMatchObject({ statusCode: 403, code: 'runner_credential_required' });
      expect(sessions()).toEqual([]);

      await send(taskId, gateway, notice()).expect(200);
      // Nor does another device get the receipt of a repeated id.
      await send(taskId, pair('other'), notice()).expect(403);
      expect(rows()).toHaveLength(1);
    });

    it('takes the shared service credential for a task it claimed itself, and no person’s session at all', async () => {
      const byService = await startAs(SERVICE_TOKEN);
      await send(byService, gateway, notice()).expect(403);
      await send(byService, SERVICE_TOKEN, notice()).expect(200);

      const byPerson = await startAs(owner);
      expect((await send(byPerson, owner, notice()).expect(403)).body).toMatchObject({ code: 'runner_credential_required' });
      expect((await send(byPerson, gateway, notice()).expect(403)).body).toMatchObject({ code: 'runner_identity_mismatch' });
      expect(rows()).toHaveLength(1);
    });

    it('answers 200 twice with the same body, then the refusals with their codes', async () => {
      const taskId = await startAs(gateway);
      const post = (body: Record<string, unknown>) => send(taskId, gateway, body);
      const first = await post(notice()).expect(200);
      expect((await post(notice()).expect(200)).body).toEqual(first.body);
      await post(notice({ type: 'file' })).expect(400);
      expect((await post(notice({ runner_id: 'runner-2' })).expect(409)).body).toMatchObject({ statusCode: 409, code: 'task_not_owned' });
      for (let index = 2; index < 6; index += 1) await post(notice({ id: noticeId(index) })).expect(200);
      expect((await post(notice({ id: noticeId(9) })).expect(429)).body).toMatchObject({ statusCode: 429, code: 'run_notice_limit' });
    });

    it('takes the credential PATCH takes, not the reviewer’s', () => {
      const guard = (name: 'deliveries' | 'patch' | 'review') =>
        Reflect.getMetadata(REVIEWER_ROUTE, TasksController.prototype[name]) as unknown;
      expect(guard('deliveries')).toBe(guard('patch'));
      expect(guard('review')).toBe(true);
    });
  });
});
