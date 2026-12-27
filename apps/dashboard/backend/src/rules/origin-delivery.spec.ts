import { BadRequestException } from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, chatMessages, chatSessions, ruleRuns, tasks } from '../db/schema';
import { EventsService } from '../events/events.service';
import { TasksController } from '../tasks/tasks.controller';
import { TasksService } from '../tasks/tasks.service';
import { RulesService, type CreateRuleInput } from './rules.service';

// H7.2d: where the accepted result of an agent's rule is written.
const T0 = new Date('2026-12-12T09:00:00.000Z');
const tokenStore = { read: () => null, save: () => {}, clear: () => {} } as never;

describe('an agent rule writes its result to the chat that made it', () => {
  let db: DrizzleDb;
  let rules: RulesService;
  let events: EventsService;
  let tasksService: TasksService;
  let keys = 0;

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    rules = new RulesService(db, events);
    tasksService = new TasksService(db, events, tokenStore, rules);
    db.insert(agents).values({ id: 'hera', name: 'Hera', persona: 'p', task: 't', brand: 'claude', created_at: T0, updated_at: T0 }).run();
  });
  afterEach(() => db.$client.close());

  const chat = (cli = 'cli-1') =>
    db.insert(chatSessions).values({ agent_id: 'hera', brand: 'claude', cli_session_id: cli, title: 'Sohbet', created_at: T0 }).returning().get();
  const body = (over: Record<string, unknown> = {}): CreateRuleInput => ({
    name: 'Derleme', prompt: 'Derlemeyi kontrol et.', enabled: true, trigger_kind: 'schedule',
    trigger_config: { type: 'daily', at: '09:00' }, mode: 'single', requested_agent_id: 'hera', runner: 'desktop',
    pre_approved: [], timezone: 'Europe/Istanbul', created_via: 'agent', created_session_id: 'gw-1', created_agent_id: 'hera',
    ...over,
  } as unknown as CreateRuleInput);
  const agentRule = (over: Record<string, unknown> = {}) => rules.create(body(over), T0);
  const accept = (ruleId: number, output: string) => {
    const { run, task } = rules.runNow(ruleId, `k-${++keys}`, 'test');
    const reported = tasksService.patch(task!.id, { status: 'done', output });
    tasksService.review(reported.id, { accepted: true, evidence: 'ok', expected_updated_at: reported.updated_at.toISOString() });
    return run.id;
  };
  const detail = (runId: number) => db.select().from(ruleRuns).where(eq(ruleRuns.id, runId)).get()!.detail!;
  const messagesOf = (id: number) => db.select().from(chatMessages).where(eq(chatMessages.chat_session_id, id)).orderBy(chatMessages.seq).all();

  describe('at create', () => {
    it('defaults to the chat that made the rule', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      expect(rule.delivery_targets).toEqual([{ type: 'origin_chat', chat_session_id: origin.id }]);
      expect(rule.delivers_to).toBe('origin_chat');
      expect(agentRule({ created_conversation_id: `chat-${origin.id}`, deliver_to: 'origin_chat' }).delivers_to).toBe('origin_chat');
    });

    it('keeps the old result chat when asked', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}`, deliver_to: 'result_chat' });
      expect(rule.delivery_targets).toEqual([{ type: 'agent_chat' }]);
      expect(rule.delivers_to).toBe('result_chat');
    });

    it.each([undefined, null, '', 'chat-', 'chat-x', 'room-1', 'chat-0', 'chat-9999'])(
      'falls back to the result chat when the conversation is %p',
      (id) => {
        chat();
        const rule = agentRule(id === undefined ? {} : { created_conversation_id: id });
        expect(rule.delivery_targets).toEqual([{ type: 'agent_chat' }]);
        expect(rule.delivers_to).toBe('result_chat');
      },
    );

    it('does not write into another rule\'s result chat', () => {
      const result = chat('routine-result:5');
      expect(agentRule({ created_conversation_id: `chat-${result.id}` }).delivers_to).toBe('result_chat');
    });

    it('falls back to the result chat when the chat belongs to another agent', () => {
      db.insert(agents).values({ id: 'zeus', name: 'Zeus', persona: 'p', task: 't', brand: 'claude', created_at: T0, updated_at: T0 }).run();
      const other = db.insert(chatSessions).values({ agent_id: 'zeus', brand: 'claude', cli_session_id: 'cli-z', title: 'Z', created_at: T0 }).returning().get();
      const rule = agentRule({ created_conversation_id: `chat-${other.id}` });
      expect(rule.delivery_targets).toEqual([{ type: 'agent_chat' }]);
      expect(rule.delivers_to).toBe('result_chat');
      const bare = db.insert(chatSessions).values({ agent_id: null, brand: 'claude', cli_session_id: 'cli-b', title: 'B', created_at: T0 }).returning().get();
      expect(agentRule({ created_conversation_id: `chat-${bare.id}` }).delivers_to).toBe('result_chat');
    });

    it('accepts a chat of the requested agent when the creator differs', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}`, created_agent_id: 'someone-else' });
      expect(rule.delivers_to).toBe('origin_chat');
    });

    it('refuses a deliver_to that is not one of the two', () => {
      for (const deliver_to of ['x', '', 1, 'this_chat']) {
        expect(() => agentRule({ deliver_to })).toThrow(BadRequestException);
      }
      expect(() => agentRule({ created_conversation_id: 5 })).toThrow(BadRequestException);
    });

    it('still refuses delivery_targets from the client', () => {
      expect(() => agentRule({ delivery_targets: [{ type: 'origin_chat', chat_session_id: 1 }] })).toThrow(BadRequestException);
    });

    it('leaves a user rule alone, and refuses the agent-only fields on it', () => {
      const user = rules.create(body({ created_via: 'user', created_session_id: undefined, created_agent_id: undefined }), T0);
      expect(user.delivery_targets).toEqual([]);
      expect(user.delivers_to).toBeNull();
      expect(() => rules.create(body({ created_via: 'user', deliver_to: 'origin_chat' }), T0)).toThrow(BadRequestException);
      expect(() => rules.create(body({ created_via: 'user', created_conversation_id: 'chat-1' }), T0)).toThrow(BadRequestException);
    });
  });

  describe('at edit', () => {
    const codeOf = (fn: () => unknown) => {
      try { fn(); } catch (error) { return (error as BadRequestException).getResponse() as { code?: string }; }
      return null;
    };

    it('refuses a client that adds or changes the origin chat', () => {
      const origin = chat();
      const mine = chat('cli-2');
      const agent = agentRule({ created_conversation_id: `chat-${origin.id}`, deliver_to: 'result_chat' });
      const add = () => rules.patch(agent.id, { delivery_targets: [{ type: 'origin_chat', chat_session_id: mine.id }] } as never, T0);
      expect(() => add()).toThrow(BadRequestException);
      expect(codeOf(add)?.code).toBe('origin_chat_not_editable');
      const set = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const change = () => rules.patch(set.id, { delivery_targets: [{ type: 'origin_chat', chat_session_id: mine.id }] } as never, T0);
      expect(codeOf(change)?.code).toBe('origin_chat_not_editable');
      const user = rules.create(body({ created_via: 'user', created_session_id: undefined, created_agent_id: undefined }), T0);
      expect(codeOf(() => rules.patch(user.id, { delivery_targets: [{ type: 'origin_chat', chat_session_id: mine.id }] } as never, T0))?.code)
        .toBe('origin_chat_not_editable');
      expect(rules.get(set.id).delivery_targets).toEqual([{ type: 'origin_chat', chat_session_id: origin.id }]);
    });

    it('lets an edit echo the origin chat it already has', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const patched = rules.patch(rule.id, { delivery_targets: [{ type: 'origin_chat', chat_session_id: origin.id }], name: 'Yeni ad' } as never, T0);
      expect(patched.delivery_targets).toEqual([{ type: 'origin_chat', chat_session_id: origin.id }]);
    });
  });

  describe('at delivery', () => {
    it('writes one marked message to the origin chat and starts no turn', () => {
      const origin = chat();
      db.insert(chatMessages).values({ chat_session_id: origin.id, seq: 0, kind: 'user', text: 'kur şunu' }).run();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const runId = accept(rule.id, 'Derleme temiz.\n\n- 3 test geçti');

      const rows = messagesOf(origin.id);
      expect(rows).toHaveLength(2);
      expect(rows[1]).toMatchObject({ seq: 1, kind: 'text', text: 'Derleme temiz.\n\n- 3 test geçti', stable_id: `routine-result:${runId}` });
      expect(JSON.parse(rows[1].input!)).toEqual({ source: { kind: 'automation', id: rule.id, name: 'Derleme' } });
      expect(detail(runId).delivery).toEqual([{ type: 'origin_chat', chat_session_id: origin.id, status: 'sent' }]);
      // No result chat, and no task but the one the rule fired.
      expect(db.select().from(chatSessions).all()).toHaveLength(1);
      expect(db.select().from(tasks).all()).toHaveLength(1);
    });

    const eventsOf = (id: number) => events.since(0).events
      .filter((e) => e.collection === 'chat_sessions' && e.entity_id === String(id)).map((e) => e.kind);
    const activityOf = (id: number) => db.select({ at: chatSessions.last_activity_at }).from(chatSessions).where(eq(chatSessions.id, id)).get()!.at;

    it('moves the origin chat up and says a result landed, once per run', () => {
      const origin = chat();
      expect(activityOf(origin.id)).toBeNull();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const runId = accept(rule.id, 'sonuç');
      const stamped = activityOf(origin.id);
      expect(stamped).toBeInstanceOf(Date);
      // An old client reads `updated` and ignores the rest, so both are sent.
      expect(eventsOf(origin.id)).toEqual(['updated', 'delivered']);

      // The same run delivered again (a retry after a crash) writes no row, so it changes nothing.
      const run = db.select().from(ruleRuns).where(eq(ruleRuns.id, runId)).get()!;
      db.update(ruleRuns).set({ detail: { ...run.detail!, delivery: [{ type: 'origin_chat', chat_session_id: origin.id, status: 'ready_unposted' }] } })
        .where(eq(ruleRuns.id, runId)).run();
      rules.deliverPendingAgentChats();
      expect(messagesOf(origin.id)).toHaveLength(1);
      expect(eventsOf(origin.id)).toEqual(['updated', 'delivered']);
      expect(activityOf(origin.id)).toEqual(stamped);
    });

    it('moves a result chat up when a result lands in it, without the delivered event', () => {
      const rule = agentRule({ deliver_to: 'result_chat' });
      const runId = accept(rule.id, 'sonuç');
      const result = db.select().from(chatSessions).where(eq(chatSessions.cli_session_id, `routine-result:${runId}`)).get()!;
      expect(result.last_activity_at).toBeInstanceOf(Date);
      expect(eventsOf(result.id)).not.toContain('delivered');
    });

    it('does not write twice when delivery is tried again', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const runId = accept(rule.id, 'sonuç');
      rules.deliverPendingAgentChats();
      rules.completeRoutineDelivery(db.select().from(tasks).get()!);
      expect(messagesOf(origin.id)).toHaveLength(1);
      expect(detail(runId).delivery).toEqual([{ type: 'origin_chat', chat_session_id: origin.id, status: 'sent' }]);
    });

    it('does not deliver before the review accepts it', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const { task } = rules.runNow(rule.id, 'k-pre', 'test');
      tasksService.patch(task!.id, { status: 'done', output: 'bekliyor' });
      rules.deliverPendingAgentChats();
      expect(messagesOf(origin.id)).toHaveLength(0);
    });

    it('falls to the result chat, and says so, when the origin chat is gone', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      db.delete(chatSessions).where(eq(chatSessions.id, origin.id)).run();
      const runId = accept(rule.id, 'sonuç');
      const result = db.select().from(chatSessions).all();
      expect(result).toHaveLength(1);
      expect(result[0].cli_session_id).toBe(`routine-result:${runId}`);
      expect(messagesOf(result[0].id)).toEqual([expect.objectContaining({ kind: 'text', text: 'sonuç' })]);
      expect(detail(runId).origin_missing).toBe(true);
      expect(detail(runId).delivery).toEqual([{ type: 'origin_chat', chat_session_id: result[0].id, status: 'sent' }]);
    });

    it('keeps the result chat for a rule that asked for it', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}`, deliver_to: 'result_chat' });
      const runId = accept(rule.id, 'sonuç');
      expect(messagesOf(origin.id)).toHaveLength(0);
      const result = db.select().from(chatSessions).where(eq(chatSessions.cli_session_id, `routine-result:${runId}`)).get();
      expect(messagesOf(result!.id)).toHaveLength(1);
      expect(detail(runId).origin_missing).toBeUndefined();
    });

    it.each(['[SILENT]', ' [SILENT] ', '\n[SILENT]\n\n'])('writes nothing for the silent output %j', (output) => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const runId = accept(rule.id, output);
      expect(messagesOf(origin.id)).toHaveLength(0);
      expect(db.select().from(chatSessions).all()).toHaveLength(1);
      expect(detail(runId).delivery).toEqual([{ type: 'origin_chat', chat_session_id: origin.id, status: 'silent' }]);
    });

    const MARK = '[no-progress] Görev hatasız bitti ama çalışma dizininde (HEAD, git durumu, diff) hiçbir değişiklik yok.';

    it('is silent when the runner appended its no-progress mark to [SILENT]', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      const runId = accept(rule.id, `[SILENT]\n\n${MARK}`);
      expect(messagesOf(origin.id)).toHaveLength(0);
      expect(detail(runId).delivery).toEqual([{ type: 'origin_chat', chat_session_id: origin.id, status: 'silent' }]);
    });

    it('never writes the no-progress mark to the origin chat or the result chat', () => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      accept(rule.id, `Her şey yolunda.\n\n${MARK}`);
      expect(messagesOf(origin.id).map((m) => m.text)).toEqual(['Her şey yolunda.']);
      const viaResult = agentRule({ deliver_to: 'result_chat' });
      const runId = accept(viaResult.id, `Her şey yolunda.\n\n${MARK}`);
      const result = db.select().from(chatSessions).where(eq(chatSessions.cli_session_id, `routine-result:${runId}`)).get();
      expect(messagesOf(result!.id).map((m) => m.text)).toEqual(['Her şey yolunda.']);
    });

    it('tells the review a silent run only for an agent rule', () => {
      const agent = agentRule();
      const { task } = rules.runNow(agent.id, 'k-sil', 'test');
      const reported = tasksService.patch(task!.id, { status: 'done', output: `[SILENT]\n\n${MARK}` });
      const view = new TasksController(tasksService).get(String(reported.id));
      expect(view.silent_result).toBe(true);
      const user = rules.create(body({ created_via: 'user', created_session_id: undefined, created_agent_id: undefined }), T0);
      const second = rules.runNow(user.id, 'k-usr', 'test').task!;
      const userTask = tasksService.patch(second.id, { status: 'done', output: '[SILENT]' });
      expect(new TasksController(tasksService).get(String(userTask.id)).silent_result).toBe(false);
      const loud = rules.runNow(agent.id, 'k-loud', 'test').task!;
      expect(new TasksController(tasksService).get(String(tasksService.patch(loud.id, { status: 'done', output: 'bir şey var' }).id)).silent_result).toBe(false);
    });

    it('is silent for the result chat too', () => {
      const rule = agentRule({ deliver_to: 'result_chat' });
      const runId = accept(rule.id, '[SILENT]');
      expect(db.select().from(chatSessions).all()).toHaveLength(0);
      expect(detail(runId).delivery).toEqual([{ type: 'agent_chat', status: 'silent' }]);
    });

    it.each(['[SILENT] ama bir şey var', 'Not: [SILENT]', '[silent]', '[SILENT] [SILENT]'])('delivers the mixed output %j', (output) => {
      const origin = chat();
      const rule = agentRule({ created_conversation_id: `chat-${origin.id}` });
      accept(rule.id, output);
      expect(messagesOf(origin.id)).toEqual([expect.objectContaining({ text: output })]);
    });

    it('does not treat a user rule\'s [SILENT] as silence', () => {
      const user = rules.create(body({
        created_via: 'user', created_session_id: undefined, created_agent_id: undefined, delivery_targets: [{ type: 'agent_chat' }],
      }), T0);
      accept(user.id, '[SILENT]');
      expect(db.select().from(chatMessages).all()).toEqual([expect.objectContaining({ text: '[SILENT]' })]);
    });
  });

  describe('the prompt of a run', () => {
    it('tells an agent rule to answer [SILENT] when nothing is new, and a user rule nothing', () => {
      const agent = rules.runNow(agentRule().id, 'k-a', 'test').task!;
      expect(agent.prompt).toContain('[SILENT]');
      expect(agent.prompt.startsWith('Derlemeyi kontrol et.')).toBe(true);
      const user = rules.create(body({ created_via: 'user', created_session_id: undefined, created_agent_id: undefined }), T0);
      expect(rules.runNow(user.id, 'k-u', 'test').task!.prompt).not.toContain('[SILENT]');
    });
  });
});
