import { BadRequestException } from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createDb, type DrizzleDb } from '../db/client';
import { agents, ruleAuditLog, ruleRuns, rules } from '../db/schema';
import { EventsService } from '../events/events.service';
import {
  AGENT_RULE_LIFETIME_DAYS,
  AGENT_RULE_MAX_RUNS_PER_HOUR,
  AGENT_RULE_MIN_INTERVAL_MINUTES,
} from './agent-rule-limits';
import { RulesService, type CreateRuleInput } from './rules.service';

// H7.2b: the limits of a rule an agent set up. Enforced here, not in the
// gateway: the gateway's own check can be skipped by any caller of /rules.

const MIN = 60_000;
const DAY = 24 * 60 * MIN;

describe('agent rule limits (H7.2b)', () => {
  let db: DrizzleDb;
  let service: RulesService;
  const t0 = new Date('2026-12-12T08:00:00.000Z');
  const agentBase: CreateRuleInput = {
    name: 'Sabah özeti',
    trigger_kind: 'schedule',
    trigger_config: { type: 'daily', at: '09:00' },
    prompt: 'Özetle',
    mode: 'single',
    requested_agent_id: 'hera',
    timezone: 'Europe/Istanbul',
    runner: 'desktop',
    pre_approved: [],
    created_via: 'agent',
    created_session_id: 'sess-1',
    created_agent_id: 'hera',
  };
  const userBase: CreateRuleInput = {
    name: 'Elle',
    trigger_kind: 'schedule',
    trigger_config: { type: 'interval', every_minutes: 5 },
    prompt: 'x',
    mode: 'single',
    timezone: 'Europe/Istanbul',
  };

  beforeEach(() => {
    db = createDb(':memory:');
    service = new RulesService(db, new EventsService(db));
    // The result chat of an agent's rule needs its agent to exist.
    db.insert(agents)
      .values({ id: 'hera', name: 'Hera', persona: 'p', task: 't', brand: 'claude', created_at: t0, updated_at: t0 })
      .run();
  });

  function codeOf(fn: () => unknown): string | undefined {
    try {
      fn();
    } catch (error) {
      expect(error).toBeInstanceOf(BadRequestException);
      return (error as BadRequestException).getResponse() instanceof Object
        ? ((error as BadRequestException).getResponse() as { code?: string }).code
        : undefined;
    }
    throw new Error('beklenen 400 gelmedi');
  }

  it('names the three limits', () => {
    expect(AGENT_RULE_MAX_RUNS_PER_HOUR).toBe(20);
    expect(AGENT_RULE_MIN_INTERVAL_MINUTES).toBe(15);
    expect(AGENT_RULE_LIFETIME_DAYS).toBe(30);
  });

  describe('create', () => {
    it('accepts every schedule kind an agent may use', () => {
      expect(() => service.create(agentBase, t0)).not.toThrow();
      expect(() =>
        service.create({ ...agentBase, trigger_config: { type: 'interval', every_minutes: 15 } }, t0),
      ).not.toThrow();
      expect(() =>
        service.create({ ...agentBase, trigger_config: { type: 'weekly', days: ['mon'], at: '09:00' } }, t0),
      ).not.toThrow();
      expect(() =>
        service.create({ ...agentBase, trigger_config: { type: 'once', at: '2026-12-13T09:00:00+03:00' } }, t0),
      ).not.toThrow();
    });

    it('refuses an interval under 15 minutes, with a code', () => {
      expect(
        codeOf(() => service.create({ ...agentBase, trigger_config: { type: 'interval', every_minutes: 14 } }, t0)),
      ).toBe('agent_rule_min_interval');
      expect(
        codeOf(() => service.create({ ...agentBase, trigger_config: { type: 'interval', every_minutes: 5 } }, t0)),
      ).toBe('agent_rule_min_interval');
    });

    it('refuses an event or status trigger', () => {
      expect(
        codeOf(() =>
          service.create(
            { ...agentBase, trigger_kind: 'event', trigger_config: { type: 'event', name: 'task.finished' } },
            t0,
          ),
        ),
      ).toBe('agent_rule_schedule_only');
      expect(
        codeOf(() =>
          service.create(
            { ...agentBase, trigger_kind: 'status', trigger_config: { type: 'status', name: 'email.unread' } },
            t0,
          ),
        ),
      ).toBe('agent_rule_schedule_only');
    });

    it('refuses pre_approved, sources and delivery targets that are not empty', () => {
      expect(codeOf(() => service.create({ ...agentBase, pre_approved: ['Bash'] }, t0))).toBe(
        'agent_rule_pre_approved',
      );
      expect(codeOf(() => service.create({ ...agentBase, sources: [{ type: 'open_work' }] }, t0))).toBe(
        'agent_rule_sources',
      );
      expect(
        codeOf(() => service.create({ ...agentBase, delivery_targets: [{ type: 'agent_chat' }] }, t0)),
      ).toBe('agent_rule_delivery_targets');
    });

    it('treats a missing pre_approved as empty and stores []', () => {
      const { pre_approved: _omit, ...withoutIt } = agentBase;
      void _omit;
      expect(service.create(withoutIt, t0).pre_approved).toEqual([]);
    });

    it('bounds name at 120 and prompt at 4000 characters', () => {
      expect(() => service.create({ ...agentBase, name: 'a'.repeat(120) }, t0)).not.toThrow();
      expect(codeOf(() => service.create({ ...agentBase, name: 'a'.repeat(121) }, t0))).toBe(
        'agent_rule_name_length',
      );
      expect(() => service.create({ ...agentBase, prompt: 'b'.repeat(4000) }, t0)).not.toThrow();
      expect(codeOf(() => service.create({ ...agentBase, prompt: 'b'.repeat(4001) }, t0))).toBe(
        'agent_rule_prompt_length',
      );
    });

    it('leaves the user\'s own rules alone: 5 minutes, long prompts, sources, no expiry', () => {
      const rule = service.create(
        { ...userBase, prompt: 'p'.repeat(9000), name: 'n'.repeat(200), pre_approved: ['Bash'] },
        t0,
      );
      expect(rule.expires_at).toBeNull();
      const explicit = service.create({ ...userBase, created_via: 'user' }, t0);
      expect(explicit.expires_at).toBeNull();
    });
  });

  describe('expiry', () => {
    it('sets expires_at 30 days after creation for a repeating agent rule', () => {
      const rule = service.create(agentBase, t0);
      expect(rule.expires_at?.getTime()).toBe(t0.getTime() + 30 * DAY);
      expect(service.list()[0].expires_at?.getTime()).toBe(t0.getTime() + 30 * DAY);
      expect(service.getPublic(rule.id).expires_at?.getTime()).toBe(t0.getTime() + 30 * DAY);
    });

    it('sets no expiry on a once rule', () => {
      const rule = service.create(
        { ...agentBase, trigger_config: { type: 'once', at: '2026-12-13T09:00:00+03:00' } },
        t0,
      );
      expect(rule.expires_at).toBeNull();
    });

    it('does not fire an expired rule: turns it off, writes skipped/expired once, flags it', () => {
      const rule = service.create(
        { ...agentBase, trigger_config: { type: 'interval', every_minutes: 15 } },
        t0,
      );
      service.tick(new Date(t0.getTime() + 16 * MIN));
      // Still alive just before the end (the missed runs in between are skipped).
      service.tick(new Date(t0.getTime() + 30 * DAY - MIN));
      expect(service.get(rule.id).enabled).toBe(true);
      const created = db.select().from(ruleRuns).where(eq(ruleRuns.rule_id, rule.id)).all();
      expect(created.some((r) => r.outcome === 'created')).toBe(true);

      const after = new Date(t0.getTime() + 30 * DAY + MIN);
      service.tick(after);
      service.tick(new Date(after.getTime() + MIN));
      const row = service.get(rule.id);
      expect(row.enabled).toBe(false);
      const expired = db
        .select()
        .from(ruleRuns)
        .where(eq(ruleRuns.rule_id, rule.id))
        .all()
        .filter((r) => r.outcome === 'skipped' && (r.detail as { reason?: string })?.reason === 'expired');
      expect(expired).toHaveLength(1);
      expect(service.list(after).find((r) => r.id === rule.id)?.expired).toBe(true);
      expect(service.list(t0).find((r) => r.id === rule.id)?.expired).toBe(false);
      const audit = db.select().from(ruleAuditLog).where(eq(ruleAuditLog.rule_id, rule.id)).all();
      expect(audit.some((a) => a.action === 'expire')).toBe(true);
    });

    it('expires a rule whose next run is still far away (a daily rule)', () => {
      const rule = service.create(agentBase, t0);
      service.tick(new Date(t0.getTime() + 30 * DAY + MIN));
      expect(service.get(rule.id).enabled).toBe(false);
    });

    it('never expires a user rule, nor a rule with no expiry', () => {
      const user = service.create({ ...userBase, trigger_config: { type: 'daily', at: '09:00' } }, t0);
      service.tick(new Date(t0.getTime() + 90 * DAY));
      expect(service.get(user.id).enabled).toBe(true);
    });

    it('pushes the expiry 30 days on when the user turns an expired rule back on', () => {
      const rule = service.create(agentBase, t0);
      const late = new Date(t0.getTime() + 31 * DAY);
      service.tick(late);
      expect(service.get(rule.id).enabled).toBe(false);
      const reopened = service.patch(rule.id, { enabled: true }, late);
      expect(reopened.expires_at?.getTime()).toBe(late.getTime() + 30 * DAY);
      expect(service.get(rule.id).enabled).toBe(true);
    });

    it('does not move the expiry on an edit that does not turn the rule on', () => {
      const rule = service.create(agentBase, t0);
      const patched = service.patch(rule.id, { name: 'Yeni ad' }, new Date(t0.getTime() + 5 * DAY));
      expect(patched.expires_at?.getTime()).toBe(t0.getTime() + 30 * DAY);
      const again = service.patch(rule.id, { enabled: true }, new Date(t0.getTime() + 6 * DAY));
      expect(again.expires_at?.getTime()).toBe(t0.getTime() + 30 * DAY);
    });
  });

  describe('expiry on the other paths (review fix 1)', () => {
    const onceCfg = { type: 'once', at: '2026-12-13T09:00:00+03:00' } as const;

    it('"run now" on an expired, still-enabled agent rule makes no task, turns it off, logs skipped/expired', () => {
      const old = new Date(Date.now() - 31 * DAY);
      const rule = service.create(agentBase, old);
      expect(service.get(rule.id).enabled).toBe(true);
      const result = service.runNow(rule.id, 'k-expired', 'legacy-user');
      expect(result.task).toBeNull();
      expect(result.run.outcome).toBe('skipped');
      expect((result.run.detail as { reason?: string }).reason).toBe('expired');
      expect(service.get(rule.id).enabled).toBe(false);
      const runs = db.select().from(ruleRuns).where(eq(ruleRuns.rule_id, rule.id)).all();
      expect(runs.filter((r) => r.outcome === 'created')).toHaveLength(0);
      expect(runs.filter((r) => (r.detail as { reason?: string })?.reason === 'expired')).toHaveLength(1);
      const audit = db.select().from(ruleAuditLog).where(eq(ruleAuditLog.rule_id, rule.id)).all();
      expect(audit.some((a) => a.action === 'expire')).toBe(true);
    });

    it('"run now" on an unexpired agent rule still makes a task', () => {
      const rule = service.create(agentBase, new Date());
      const result = service.runNow(rule.id, 'k-live', 'legacy-user');
      expect(result.run.outcome).toBe('created');
      expect(result.task).not.toBeNull();
      expect(service.get(rule.id).enabled).toBe(true);
    });

    it('gives a once agent rule edited into a repeating one a 30-day expiry', () => {
      const rule = service.create({ ...agentBase, trigger_config: onceCfg }, t0);
      expect(rule.expires_at).toBeNull();
      const later = new Date(t0.getTime() + 2 * DAY);
      const patched = service.patch(
        rule.id,
        { trigger_config: { type: 'daily', at: '09:00' } },
        later,
      );
      expect(patched.expires_at?.getTime()).toBe(later.getTime() + 30 * DAY);
    });

    it('clears the expiry when a repeating agent rule becomes a once rule', () => {
      const rule = service.create(agentBase, t0);
      expect(rule.expires_at).not.toBeNull();
      const patched = service.patch(
        rule.id,
        { trigger_config: onceCfg },
        new Date(t0.getTime() + DAY),
      );
      expect(patched.expires_at).toBeNull();
    });

    it('never gives a user rule an expiry, once or repeating', () => {
      const user = service.create(
        { ...userBase, trigger_config: { type: 'once', at: '2026-12-13T09:00:00+03:00' } },
        t0,
      );
      const patched = service.patch(user.id, { trigger_config: { type: 'daily', at: '09:00' } }, t0);
      expect(patched.expires_at).toBeNull();
      const back = service.patch(patched.id, { trigger_config: onceCfg }, t0);
      expect(back.expires_at).toBeNull();
    });
  });

  describe('hourly ceiling', () => {
    // Twenty agent rules, one run each in the same hour.
    function agentRules(count: number, every = 15) {
      return Array.from({ length: count }, (_, i) =>
        service.create(
          {
            ...agentBase,
            name: `r${i}`,
            created_session_id: `s${i}`,
            trigger_config: { type: 'interval', every_minutes: every },
          },
          t0,
        ),
      );
    }
    const outcomes = (reason?: string) =>
      db
        .select()
        .from(ruleRuns)
        .all()
        .filter((r) => (reason ? (r.detail as { reason?: string })?.reason === reason : r.outcome === 'created'));

    it('creates the first 20 runs of the hour and skips the 21st as agent_rate_limited', () => {
      const made = agentRules(21);
      service.tick(new Date(t0.getTime() + 16 * MIN));
      expect(outcomes()).toHaveLength(AGENT_RULE_MAX_RUNS_PER_HOUR);
      expect(outcomes('agent_rate_limited')).toHaveLength(1);
      // The skipped rule's schedule moved on all the same.
      const limited = outcomes('agent_rate_limited')[0];
      const rule = service.get(limited.rule_id);
      expect(rule.next_run_at!.getTime()).toBeGreaterThan(t0.getTime() + 16 * MIN);
      expect(made).toHaveLength(21);
    });

    it('still counts the runs of rules deleted since', () => {
      const made = agentRules(20);
      service.tick(new Date(t0.getTime() + 16 * MIN));
      for (const rule of made) service.remove(rule.id);
      expect(outcomes()).toHaveLength(0);
      agentRules(1);
      service.tick(new Date(t0.getTime() + 32 * MIN));
      expect(outcomes('agent_rate_limited')).toHaveLength(1);
      // Out of the hour, the same rule runs.
      service.tick(new Date(t0.getTime() + 78 * MIN));
      expect(outcomes()).toHaveLength(1);
    });

    it('lets them run again once the hour has passed', () => {
      agentRules(21);
      service.tick(new Date(t0.getTime() + 16 * MIN));
      expect(outcomes('agent_rate_limited')).toHaveLength(1);
      // 16 + 61 minutes: the first hour's runs are out of the window.
      service.tick(new Date(t0.getTime() + 78 * MIN));
      expect(outcomes().length).toBeGreaterThan(AGENT_RULE_MAX_RUNS_PER_HOUR);
    });

    it('does not count or limit a user rule', () => {
      agentRules(20);
      const user = service.create({ ...userBase, name: 'u' }, t0);
      service.tick(new Date(t0.getTime() + 16 * MIN));
      const mine = db.select().from(ruleRuns).where(eq(ruleRuns.rule_id, user.id)).all();
      expect(mine.every((r) => r.outcome === 'created')).toBe(true);
      expect(outcomes('agent_rate_limited')).toHaveLength(0);
    });

    it('counts a manual run of an agent rule, and a manual run is never refused for it', () => {
      const made = agentRules(20);
      service.tick(new Date(t0.getTime() + 16 * MIN));
      expect(outcomes()).toHaveLength(20);
      const manual = service.runNow(made[0].id, 'key-1', 'legacy-user');
      expect(manual.run.outcome).toBe('created');
      expect(outcomes()).toHaveLength(21);
    });
  });

  describe('a user\'s edit of an agent rule', () => {
    it('keeps the user\'s limits (5 minutes) and the source', () => {
      const rule = service.create(agentBase, t0);
      const patched = service.patch(
        rule.id,
        { trigger_kind: 'schedule', trigger_config: { type: 'interval', every_minutes: 5 } },
        t0,
      );
      expect(patched.trigger_config).toEqual({ type: 'interval', every_minutes: 5 });
      expect(patched.created_via).toBe('agent');
      expect(service.get(rule.id).created_session_id).toBe('sess-1');
      const prompt = service.patch(rule.id, { prompt: 'q'.repeat(9000) }, t0);
      expect(prompt.prompt).toHaveLength(9000);
      const approved = service.patch(rule.id, { pre_approved: ['Bash'] }, t0);
      expect(approved.pre_approved).toEqual(['Bash']);
    });
  });

  it('stores nothing for an agent rule that was refused', () => {
    expect(() => service.create({ ...agentBase, pre_approved: ['Bash'] }, t0)).toThrow();
    expect(db.select().from(rules).all()).toHaveLength(0);
    expect(db.select().from(ruleAuditLog).all()).toHaveLength(0);
  });
});
