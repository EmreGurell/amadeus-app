import { Logger } from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createDb, type DrizzleDb } from '../db/client';
import { chatSessions, devices } from '../db/schema';
import { DevicesService } from '../devices/devices.service';
import { ApprovalPushService } from './approval-push.service';
import { parseRfc3339, parseTurns, readGatewayTurns } from './gateway-turns';
import { PUSH_DEFAULTS, type PushConfig } from './push-config';
import {
  APPROVAL_NOTIFICATION_TEXT,
  UnconfiguredPushSender,
  type PushNotification,
  type PushSendResult,
  type PushSender,
  type PushTarget,
  type Scheduler,
} from './push.types';

const T0 = Date.parse('2026-12-05T10:00:00.000Z');
const SEC = 1000;
const MIN = 60 * SEC;
const IOS_TOKEN = 'a1'.repeat(32);
const IOS_TOKEN_2 = 'b2'.repeat(32);
// Gateway text that must never reach a notification.
const SECRET_TEXT = 'rm -rf /srv/secret-project && cat ~/.ssh/id_ed25519';

class FakeSender implements PushSender {
  configured = true;
  calls: Array<{ target: PushTarget; notification: PushNotification }> = [];
  result: (target: PushTarget) => PushSendResult | Promise<PushSendResult> = () => 'sent';
  async send(target: PushTarget, notification: PushNotification) {
    this.calls.push({ target, notification });
    return this.result(target);
  }
}

class FakeScheduler implements Scheduler {
  pending: Array<{ fn: () => void; delayMs: number; handle: number }> = [];
  cancelled: number[] = [];
  private next = 1;
  schedule(fn: () => void, delayMs: number) {
    const handle = this.next++;
    this.pending.push({ fn, delayMs, handle });
    return handle;
  }
  cancel(handle: unknown) {
    this.cancelled.push(handle as number);
    this.pending = this.pending.filter((p) => p.handle !== handle);
  }
  // Runs the one pending timer and lets the poll it starts finish.
  async fire() {
    const job = this.pending.shift();
    if (!job) throw new Error('no timer pending');
    job.fn();
    for (let i = 0; i < 20; i += 1) await Promise.resolve();
    await new Promise((resolve) => setImmediate(resolve));
    return job.delayMs;
  }
}

function listing(over: Record<string, unknown> = {}, awaiting: Record<string, unknown> = {}) {
  return {
    turn_id: 'turn-ap-1',
    session_id: 'chat-1',
    conversation_id: '1',
    brand: 'claude',
    state: 'running',
    last_seq: 3,
    started_at: '2026-12-05T09:59:00.000Z',
    title: SECRET_TEXT,
    awaiting_approval: {
      count: 1,
      kinds: ['Bash'],
      since: '2026-12-05T09:58:00.123456789Z',
      ids: ['ap-1a2b3c4d5e6f7a8b'],
      command: SECRET_TEXT,
      ...awaiting,
    },
    watchers: 0,
    ...over,
  };
}

const json = (body: unknown, init: ResponseInit = {}) =>
  Promise.resolve(new Response(JSON.stringify(body), { status: 200, ...init }));

describe('ApprovalPushService', () => {
  let db: DrizzleDb;
  let deviceService: DevicesService;
  let sender: FakeSender;
  let scheduler: FakeScheduler;
  let fetchMock: jest.Mock;
  let now: number;
  let wallJump: number;
  let services: ApprovalPushService[];

  beforeEach(() => {
    jest.spyOn(Logger.prototype, 'log').mockImplementation(() => undefined);
    jest.spyOn(Logger.prototype, 'warn').mockImplementation(() => undefined);
    db = createDb(':memory:');
    deviceService = new DevicesService(db);
    sender = new FakeSender();
    scheduler = new FakeScheduler();
    fetchMock = jest.fn(() => json([listing()]));
    now = T0;
    wallJump = 0;
    services = [];
    db.insert(chatSessions).values({ brand: 'claude', cli_session_id: 'cli-1', title: SECRET_TEXT, created_at: new Date(T0), updated_at: new Date(T0) } as never).run();
  });
  afterEach(() => {
    for (const service of services) service.onModuleDestroy();
    jest.restoreAllMocks();
    db.$client.close();
  });

  function make(config: Partial<PushConfig> = {}, withSender: PushSender = sender) {
    const service = new ApprovalPushService(
      deviceService,
      db,
      withSender,
      fetchMock,
      () => now + wallJump, // wall clock
      scheduler,
      { ...PUSH_DEFAULTS, enabled: true, ...config },
      () => now, // monotonic clock: moves with `now`, never with wallJump
    );
    services.push(service);
    return service;
  }

  function phone(platform: string, token?: string) {
    const enrolled = deviceService.enroll({ code: deviceService.createEnrollment().code, name: 'Cihaz', platform });
    if (token) deviceService.setOwnPushToken(enrolled.device.id, { provider: 'apns', environment: 'sandbox', token });
    return enrolled.device.id;
  }

  // The warm-up poll (no due approvals yet) so later polls are steady state.
  async function warmed(config: Partial<PushConfig> = {}) {
    const service = make(config);
    fetchMock.mockImplementationOnce(() => json([]));
    await service.pollOnce();
    return service;
  }

  it('flag off: no timer, no gateway request', async () => {
    phone('ios', IOS_TOKEN);
    const service = make({ enabled: false });
    service.onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
    expect(await service.pollOnce()).toEqual({ kind: 'disabled' });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('flag on but sender unconfigured (default binding): no timer, no request', async () => {
    phone('ios', IOS_TOKEN);
    const service = make({}, new UnconfiguredPushSender());
    service.onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('no eligible device: the gateway is not polled', async () => {
    phone('desktop');
    phone('ios'); // paired, no token
    const service = make();
    expect(await service.pollOnce()).toEqual({ kind: 'no_targets' });
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('sends a fixed-text notification with an href to an existing chat, to every live ios device with a token', async () => {
    const ios = phone('ios', IOS_TOKEN);
    const ios2 = phone('ios', IOS_TOKEN_2);
    phone('ios');
    phone('android'); // no push for android yet (APNs only)
    const revoked = phone('ios', 'cd'.repeat(32));
    deviceService.revoke(revoked);
    const service = await warmed();
    now = T0 + 5 * SEC; // since was 2 min ago
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
    expect(sender.calls.map((c) => c.target.id).sort()).toEqual([ios, ios2].sort());
    for (const { notification } of sender.calls) {
      expect(notification).toEqual({
        title: APPROVAL_NOTIFICATION_TEXT.title,
        body: APPROVAL_NOTIFICATION_TEXT.body,
        data: { kind: 'approval_request', href: '/sohbet/1' },
      });
      const text = JSON.stringify(notification);
      expect(text).not.toContain('rm -rf');
      expect(text).not.toContain('ap-1a2b');
      expect(text).not.toContain('turn-ap');
      expect(text).not.toContain('Bash');
    }
    // The same approval is not sent again.
    now += 10 * MIN;
    await service.pollOnce();
    expect(sender.calls).toHaveLength(2);
  });

  it('href only for a chat row that exists here, and only for a plain numeric id', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed({ pollMaxNotifications: 10 });
    fetchMock.mockImplementation(() =>
      json([
        listing({ turn_id: 't-missing', conversation_id: '999' }, { ids: ['ap-a'] }),
        listing({ turn_id: 't-path', conversation_id: '../../etc' }, { ids: ['ap-b'] }),
        listing({ turn_id: 't-new' , conversation_id: '' }, { ids: ['ap-c'] }),
        listing({ turn_id: 't-hex', conversation_id: '0x1' }, { ids: ['ap-d'] }),
      ]),
    );
    await service.pollOnce();
    expect(sender.calls).toHaveLength(4);
    for (const call of sender.calls) expect(call.notification.data).toEqual({ kind: 'approval_request' });
  });

  it('never sends to a device revoked between listing and sending', async () => {
    const first = phone('ios', IOS_TOKEN);
    const second = phone('ios', IOS_TOKEN_2);
    const service = await warmed();
    // Whichever device is sent to first revokes the other one.
    sender.result = (target) => {
      deviceService.revoke(target.id === first ? second : first);
      return 'sent';
    };
    await service.pollOnce();
    expect(sender.calls).toHaveLength(1);
    expect([first, second]).toContain(sender.calls[0].target.id);
  });

  it('invalid_token drops that device token; a failure on one device does not stop the others', async () => {
    const dead = phone('ios', IOS_TOKEN);
    const broken = phone('ios', IOS_TOKEN_2);
    const fine = phone('ios', 'cd'.repeat(32));
    const service = await warmed();
    sender.result = (target) => {
      if (target.id === dead) return 'invalid_token';
      if (target.id === broken) throw new Error('boom');
      return 'sent';
    };
    await service.pollOnce();
    expect(sender.calls.map((c) => c.target.id).sort()).toEqual([dead, broken, fine].sort());
    const tokenOf = (id: string) => db.select().from(devices).where(eq(devices.id, id)).get()!.push_token;
    expect(tokenOf(dead)).toBeNull();
    expect(tokenOf(broken)).toBe(IOS_TOKEN_2);
    expect(tokenOf(fine)).toBe('cd'.repeat(32));
  });

  it('missing watchers (old gateway): nothing is sent', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed();
    const old = listing();
    delete (old as Record<string, unknown>).watchers;
    fetchMock.mockImplementation(() => json([old]));
    now += 60 * MIN;
    await service.pollOnce();
    expect(sender.calls).toHaveLength(0);
  });

  it('finished turn and below-threshold approvals: nothing is sent', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed();
    fetchMock.mockImplementation(() =>
      json([
        listing({ state: 'done' }),
        listing({ turn_id: 't-fresh' }, { since: '2026-12-05T09:59:30Z', ids: ['ap-fresh'] }),
        listing({ turn_id: 't-watched', watchers: 1 }, { ids: ['ap-watched'] }),
      ]),
    );
    await service.pollOnce();
    expect(sender.calls).toHaveLength(0);
  });

  it('a malformed or failing gateway answer does not throw, and backs off up to a cap', async () => {
    phone('ios', IOS_TOKEN);
    const service = make({ pollIntervalMs: 15 * SEC, maxBackoffMs: 5 * MIN });
    const answers = [
      () => Promise.reject(new Error('ECONNREFUSED http://gateway')),
      () => Promise.resolve(new Response('nope', { status: 500 })),
      () => Promise.resolve(new Response('{not json', { status: 200 })),
      () => json({ turns: [] }),
      () => Promise.resolve(new Response('x'.repeat(2048), { status: 200 })),
      () => Promise.reject(new Error('again')),
    ];
    const reasons: string[] = [];
    const delays: number[] = [];
    for (const answer of answers) {
      fetchMock.mockImplementationOnce(answer);
      const outcome = await make({ maxResponseBytes: 1024 }).pollOnce();
      reasons.push(outcome.kind === 'error' ? outcome.reason : outcome.kind);
    }
    expect(reasons).toEqual(['network', 'http', 'invalid_json', 'invalid_shape', 'too_large', 'network']);

    fetchMock.mockImplementation(() => Promise.reject(new Error('down')));
    service.onModuleInit();
    for (let i = 0; i < 8; i += 1) delays.push(await scheduler.fire());
    expect(delays).toEqual([15, 30, 60, 120, 240, 300, 300, 300].map((s) => s * SEC));
    // Recovery returns to the plain interval.
    fetchMock.mockImplementation(() => json([]));
    await scheduler.fire();
    expect(scheduler.pending[0].delayMs).toBe(15 * SEC);
    expect(sender.calls).toHaveLength(0);
  });

  it('a malformed entry is skipped while the rest of the list is used', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed();
    fetchMock.mockImplementation(() =>
      json([null, 'x', { turn_id: 7 }, listing({}, { ids: ['ok', 'bad id with spaces'] }), listing({ turn_id: 't-2' }, { ids: ['ap-good'] })]),
    );
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
    expect(sender.calls).toHaveLength(1);
  });

  it('polls never overlap: a second call joins the running one', async () => {
    phone('ios', IOS_TOKEN);
    const service = make();
    let release!: (r: Response) => void;
    fetchMock.mockImplementation(() => new Promise<Response>((resolve) => { release = resolve; }));
    const a = service.pollOnce();
    const b = service.pollOnce();
    await Promise.resolve();
    expect(fetchMock).toHaveBeenCalledTimes(1);
    release(new Response('[]'));
    expect(await a).toEqual(await b);
    // The timer chain schedules the next poll only after the previous finished.
    service.onModuleInit();
    expect(scheduler.pending).toHaveLength(1);
  });

  it('onModuleDestroy clears the timer and no further poll is scheduled', async () => {
    phone('ios', IOS_TOKEN);
    const service = make();
    service.onModuleInit();
    expect(scheduler.pending).toHaveLength(1);
    service.onModuleDestroy();
    expect(scheduler.pending).toHaveLength(0);
    expect(scheduler.cancelled).toHaveLength(1);
  });

  it('the same turn listed twice in one answer yields one notification per device', async () => {
    phone('ios', IOS_TOKEN);
    phone('ios', IOS_TOKEN_2);
    const service = await warmed();
    fetchMock.mockImplementation(() => json([listing(), listing({ watchers: 0 }, { ids: ['ap-other'] })]));
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
    expect(sender.calls).toHaveLength(2);
  });

  it('total cap counts approvals, not devices: 3 per poll, the rest on later polls, oldest first', async () => {
    phone('ios', IOS_TOKEN);
    phone('ios', IOS_TOKEN_2);
    const service = await warmed();
    // t-0 opened first (09:50), t-4 last (09:54).
    fetchMock.mockImplementation(() =>
      json([0, 1, 2, 3, 4].map((i) => listing({ turn_id: `t-${i}` }, { ids: [`ap-${i}`], since: `2026-12-05T09:5${i}:00Z` }))),
    );
    now = T0 + 15 * SEC;
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 3 });
    expect(sender.calls).toHaveLength(6); // 3 approvals × 2 phones
    now += 15 * SEC;
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 2 });
    expect(sender.calls).toHaveLength(10);
    now += 15 * SEC;
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 0 });
  });

  it('an impossible calendar date in `since` is treated as no `since`: nothing is sent', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed();
    fetchMock.mockImplementation(() => json([listing({}, { since: '2026-02-30T11:00:00Z' })]));
    for (let i = 0; i < 5; i += 1) {
      now += 10 * MIN;
      await service.pollOnce();
    }
    expect(sender.calls).toHaveLength(0);
  });

  it('request timeout: a fetch that honours the abort signal ends as `timeout`, and the chain goes on with backoff', async () => {
    phone('ios', IOS_TOKEN);
    const service = make({ requestTimeoutMs: 10 * SEC });
    const signals: AbortSignal[] = [];
    const hanging = (_url: string, init: RequestInit) =>
      new Promise<Response>((_resolve, reject) => {
        const signal = init.signal!;
        signals.push(signal);
        signal.addEventListener('abort', () => reject(signal.reason as Error));
      });
    fetchMock.mockImplementation(hanging);

    const outcome = service.pollOnce();
    await Promise.resolve();
    expect(scheduler.pending.map((p) => p.delayMs)).toEqual([10 * SEC]);
    await scheduler.fire(); // the timeout fires
    expect(signals[0].aborted).toBe(true);
    expect(await outcome).toEqual({ kind: 'error', reason: 'timeout' });
    expect(scheduler.pending).toHaveLength(0);

    // Through the timer chain: poll, timeout, next poll scheduled with backoff.
    service.onModuleInit();
    await scheduler.fire(); // poll starts and hangs
    expect(scheduler.pending.map((p) => p.delayMs)).toEqual([10 * SEC]);
    await scheduler.fire(); // timeout
    expect(scheduler.pending.map((p) => p.delayMs)).toEqual([60 * SEC]); // second consecutive failure
    fetchMock.mockImplementation(() => json([]));
    await scheduler.fire();
    expect(scheduler.pending.map((p) => p.delayMs)).toEqual([15 * SEC]);
  });

  it('onModuleDestroy during a poll: the poll ends without sending and no new timer is set', async () => {
    phone('ios', IOS_TOKEN);
    const service = make();
    let release!: (r: Response) => void;
    fetchMock.mockImplementation(() => new Promise<Response>((resolve) => { release = resolve; }));
    now = T0 + 5 * SEC; // the listed approval is due
    service.onModuleInit();
    await scheduler.fire(); // poll in flight, waiting on the gateway
    expect(fetchMock).toHaveBeenCalledTimes(1);
    service.onModuleDestroy();
    release(new Response(JSON.stringify([listing()])));
    for (let i = 0; i < 20; i += 1) await Promise.resolve();
    await new Promise((resolve) => setImmediate(resolve));
    expect(sender.calls).toHaveLength(0);
    expect(scheduler.pending).toHaveLength(0); // neither a next poll nor a leftover timeout
    expect(await service.pollOnce()).toEqual({ kind: 'stopped' });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('bridge: an approval withdrawn before the threshold never notifies', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed();
    fetchMock.mockImplementation(() => json([listing({}, { since: '2026-12-05T09:59:30Z' })]));
    now = T0 + 10 * SEC; // 40 s waited
    await service.pollOnce();
    // CLI tool timeout withdrew it; the turn keeps running.
    fetchMock.mockImplementation(() => json([listing({}, { count: 0, kinds: [], since: undefined, ids: undefined })]));
    for (let i = 0; i < 10; i += 1) {
      now += 30 * SEC;
      await service.pollOnce();
    }
    expect(sender.calls).toHaveLength(0);
  });

  it('restart: approvals already long overdue on the first poll yield a single notification', async () => {
    phone('ios', IOS_TOKEN);
    const service = make();
    fetchMock.mockImplementation(() =>
      json([
        listing({ turn_id: 't-1' }, { ids: ['ap-1'], since: '2026-12-05T09:00:00Z' }),
        listing({ turn_id: 't-2' }, { ids: ['ap-2'], since: '2026-12-05T09:10:00Z' }),
        listing({ turn_id: 't-3' }, { ids: ['ap-3'], since: '2026-12-05T09:20:00Z' }),
      ]),
    );
    await service.pollOnce();
    now += 10 * MIN;
    await service.pollOnce();
    expect(sender.calls).toHaveLength(1);
  });

  describe('the same token on two device rows (one phone paired twice)', () => {
    it('one notification per token; revoking one row keeps the other as target; both revoked: none', async () => {
      const first = phone('ios', IOS_TOKEN);
      const second = phone('ios', IOS_TOKEN);
      const service = await warmed();
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-a' }, { ids: ['ap-a'] })]));
      await service.pollOnce();
      expect(sender.calls).toHaveLength(1);
      const firstTarget = sender.calls[0].target.id;
      expect([first, second]).toContain(firstTarget);

      deviceService.revoke(firstTarget);
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-b' }, { ids: ['ap-b'] })]));
      now += 15 * SEC;
      await service.pollOnce();
      expect(sender.calls.map((c) => c.target.id)).toEqual([firstTarget, firstTarget === first ? second : first]);

      deviceService.revoke(firstTarget === first ? second : first);
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-c' }, { ids: ['ap-c'] })]));
      now += 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'no_targets' });
      expect(sender.calls).toHaveLength(2);
    });

    it('invalid_token clears the token from both rows', async () => {
      const first = phone('ios', IOS_TOKEN);
      const second = phone('ios', IOS_TOKEN);
      const keeper = phone('ios', IOS_TOKEN_2);
      const service = await warmed();
      sender.result = (target) => (target.token === IOS_TOKEN ? 'invalid_token' : 'sent');
      await service.pollOnce();
      expect(sender.calls).toHaveLength(2); // one per token
      const tokenOf = (id: string) => db.select().from(devices).where(eq(devices.id, id)).get()!.push_token;
      expect(tokenOf(first)).toBeNull();
      expect(tokenOf(second)).toBeNull();
      expect(tokenOf(keeper)).toBe(IOS_TOKEN_2);
    });
  });

  it('a send that reached no device does not use the delivered quota; the next approval of the turn still goes out', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed({ windowMaxNotifications: 1 });
    sender.result = () => 'failed';
    fetchMock.mockImplementation(() => json([listing({}, { count: 2, ids: ['ap-1', 'ap-2'] })]));
    for (const offset of [0, MIN, 6 * MIN]) {
      now = T0 + offset;
      await service.pollOnce();
    }
    expect(sender.calls).toHaveLength(3); // ap-1: three tries, then given up
    sender.result = () => 'sent';
    now += 15 * SEC;
    expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 }); // ap-2, despite a window of 1
    expect(sender.calls).toHaveLength(4);
  });

  it('durations use the monotonic clock: a wall clock jump does not free the hourly window', async () => {
    phone('ios', IOS_TOKEN);
    const service = await warmed({ windowMaxNotifications: 1 });
    fetchMock.mockImplementation(() => json([listing({ turn_id: 't-a' }, { ids: ['ap-a'] }), listing({ turn_id: 't-b' }, { ids: ['ap-b'] })]));
    await service.pollOnce();
    expect(sender.calls).toHaveLength(1);
    wallJump = 3 * 60 * MIN; // wall clock 3 h ahead, 15 s really passed
    now += 15 * SEC;
    await service.pollOnce();
    wallJump = 0;
    now += 15 * SEC;
    await service.pollOnce();
    expect(sender.calls).toHaveLength(1);
    now = T0 + 60 * MIN;
    await service.pollOnce();
    expect(sender.calls).toHaveLength(2);
  });

  describe('only a real send is recorded as an attempt', () => {
    const policyOf = (service: ApprovalPushService) => service['policy'];

    it('every target revoked while the gateway answer is awaited: nothing is counted; after three such polls a re-paired phone still gets it', async () => {
      let current = phone('ios', IOS_TOKEN);
      const service = await warmed();
      // The gateway answer arrives only after the phone was unpaired, so the
      // poll starts with a target and ends with none.
      fetchMock.mockImplementation(() => {
        deviceService.revoke(current);
        return json([listing()]);
      });
      // The same spacing as three real failures (retry delays 1 and 5 min).
      for (const offset of [0, MIN, 6 * MIN]) {
        now = T0 + offset;
        expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
        expect(sender.calls).toHaveLength(0);
        expect(policyOf(service).size()).toMatchObject({ window: 0, failures: 0 });
        current = phone('ios', IOS_TOKEN); // paired again before the next poll
      }
      fetchMock.mockImplementation(() => json([listing()]));
      now = T0 + 6 * MIN + 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls.map((c) => c.target.id)).toEqual([current]);
      expect(policyOf(service).size()).toMatchObject({ window: 1, failures: 0 });
    });

    it('every target no longer current at its send (revoked or re-registered): no call, no try counted, sent on the next poll', async () => {
      phone('ios', IOS_TOKEN);
      phone('ios', IOS_TOKEN_2);
      const service = await warmed();
      // The per-device re-check right before sending says no for each one.
      const spy = jest.spyOn(deviceService, 'isPushTargetCurrent').mockReturnValue(false);
      for (const offset of [0, MIN, 6 * MIN]) {
        now = T0 + offset;
        expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
        expect(policyOf(service).size()).toMatchObject({ window: 0, failures: 0 });
      }
      expect(spy).toHaveBeenCalledTimes(6);
      expect(sender.calls).toHaveLength(0);
      spy.mockRestore();
      now += 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls.map((c) => c.target.token).sort()).toEqual([IOS_TOKEN, IOS_TOKEN_2].sort());
    });

    it('cold start: a collapse on which no send happened leaves the policy cold', async () => {
      let current = phone('ios', IOS_TOKEN);
      const service = make();
      const overdue = [
        listing({ turn_id: 't-1' }, { ids: ['ap-1'], since: '2026-12-05T09:00:00Z' }),
        listing({ turn_id: 't-2' }, { ids: ['ap-2'], since: '2026-12-05T09:10:00Z' }),
      ];
      fetchMock.mockImplementationOnce(() => {
        deviceService.revoke(current);
        return json(overdue);
      });
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls).toHaveLength(0);
      current = phone('ios', IOS_TOKEN);
      fetchMock.mockImplementation(() => json(overdue));
      now += 15 * SEC;
      // Still one collapsed attempt (cold), not both approvals.
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls).toHaveLength(1);
      now += 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 0 });
      expect(sender.calls).toHaveLength(1);
    });

    it('one target skipped, the other sent: a normal delivery', async () => {
      const first = phone('ios', IOS_TOKEN);
      const second = phone('ios', IOS_TOKEN_2);
      const service = await warmed();
      sender.result = (target) => {
        deviceService.revoke(target.id === first ? second : first);
        return 'sent';
      };
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls).toHaveLength(1);
      expect(policyOf(service).size()).toMatchObject({ window: 1, failures: 0 });
      now += 10 * MIN;
      await service.pollOnce();
      expect(sender.calls).toHaveLength(1); // delivered: not sent again
    });

    it('one target skipped, the other failed: a normal failed try, retries run out after three', async () => {
      phone('ios', IOS_TOKEN);
      phone('ios', IOS_TOKEN_2);
      const service = await warmed();
      let revoked = false;
      sender.result = (target) => {
        // First send of the first poll unpairs the other phone; later polls
        // only have the remaining one.
        if (!revoked) {
          for (const t of deviceService.pushTargets()) if (t.id !== target.id) deviceService.revoke(t.id);
          revoked = true;
        }
        return 'failed';
      };
      now = T0;
      await service.pollOnce();
      expect(sender.calls).toHaveLength(1);
      expect(policyOf(service).size()).toMatchObject({ window: 0, failures: 1 });
      for (const offset of [MIN, 6 * MIN, 30 * MIN]) {
        now = T0 + offset;
        await service.pollOnce();
      }
      expect(sender.calls).toHaveLength(3); // three real tries, then given up
      expect(policyOf(service).size()).toMatchObject({ failures: 3 });
    });

    it('invalid_token only: not a try (that target is gone); a new phone still gets the approval', async () => {
      phone('ios', 'e0'.repeat(32));
      const service = await warmed();
      sender.result = () => 'invalid_token';
      for (const [i, offset] of [0, MIN, 6 * MIN].entries()) {
        if (i > 0) phone('ios', `e${i}`.repeat(32));
        now = T0 + offset;
        await service.pollOnce();
        expect(policyOf(service).size()).toMatchObject({ window: 0, failures: 0 });
        expect(deviceService.hasPushTargets()).toBe(false); // token dropped
      }
      expect(sender.calls).toHaveLength(3);
      sender.result = () => 'sent';
      const fresh = phone('ios', IOS_TOKEN);
      now = T0 + 6 * MIN + 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls.at(-1)!.target.id).toBe(fresh);
    });

    it('invalid_token next to a failure is a failed try; next to a delivery it is a delivery', async () => {
      const dead = phone('ios', IOS_TOKEN);
      phone('ios', IOS_TOKEN_2);
      const service = await warmed();
      sender.result = (target) => (target.id === dead ? 'invalid_token' : 'failed');
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-a' }, { ids: ['ap-a'] })]));
      await service.pollOnce();
      expect(policyOf(service).size()).toMatchObject({ window: 0, failures: 1 });

      phone('ios', 'f5'.repeat(32));
      sender.result = (target) => (target.token === 'f5'.repeat(32) ? 'invalid_token' : 'sent');
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-b' }, { ids: ['ap-b'] })]));
      now += 15 * SEC;
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(policyOf(service).size()).toMatchObject({ window: 1, failures: 0 });
    });
  });

  it('logs carry no token, approval id, chat id or gateway address', async () => {
    const logs: string[] = [];
    jest.spyOn(Logger.prototype, 'log').mockImplementation((m: unknown) => { logs.push(String(m)); });
    jest.spyOn(Logger.prototype, 'warn').mockImplementation((m: unknown) => { logs.push(String(m)); });
    process.env.AMADEUS_GATEWAY_URL = 'http://gateway.internal:8080';
    process.env.AMADEUS_GATEWAY_TOKEN = 'gw-secret-token';
    try {
      phone('ios', IOS_TOKEN);
      const service = make();
      service.onModuleInit();
      fetchMock.mockImplementationOnce(() => Promise.reject(new Error('connect http://gateway.internal:8080 failed')));
      await scheduler.fire();
      await scheduler.fire();
      sender.result = () => 'invalid_token';
      fetchMock.mockImplementation(() => json([listing({ turn_id: 't-9' }, { ids: ['ap-9'], since: '2026-12-05T09:59:50Z' })]));
      now = T0 + 2 * MIN;
      await service.pollOnce();
      expect(fetchMock.mock.calls[0][0]).toBe('http://gateway.internal:8080/v1/chat/turns');
      expect(fetchMock.mock.calls[0][1].headers.Authorization).toBe('Bearer gw-secret-token');
      expect(logs.length).toBeGreaterThan(0);
      const all = logs.join('\n');
      for (const secret of [IOS_TOKEN, 'ap-9', 'ap-1a2b', 'gateway.internal', 'gw-secret-token', 't-9', '/sohbet']) {
        expect(all).not.toContain(secret);
      }
    } finally {
      delete process.env.AMADEUS_GATEWAY_URL;
      delete process.env.AMADEUS_GATEWAY_TOKEN;
    }
  });
});

describe('gateway turn parsing', () => {
  it('reads RFC3339 with nanoseconds and offsets; rejects anything else', () => {
    expect(parseRfc3339('2026-12-05T06:01:02.345678912Z')).toBe(Date.parse('2026-12-05T06:01:02.345Z'));
    expect(parseRfc3339('2026-12-05T09:01:02+03:00')).toBe(Date.parse('2026-12-05T06:01:02Z'));
    expect(parseRfc3339('2026-12-04T23:31:02-06:30')).toBe(Date.parse('2026-12-05T06:01:02Z'));
    for (const bad of ['', 'yesterday', '2026-12-05', 1796450462000, null, '2026-12-05T06:01:02.1234567890Z']) {
      expect(parseRfc3339(bad)).toBeUndefined();
    }
  });

  it('checks the calendar instead of letting Date roll over', () => {
    for (const good of [
      '2028-02-29T11:00:00Z', // leap year
      '2000-02-29T11:00:00Z', // divisible by 400
      '2026-04-30T23:59:59Z',
      '2026-12-31T00:00:00+23:59',
      '2026-01-31T00:00:00-00:00',
    ]) {
      expect(parseRfc3339(good)).toBe(Date.parse(good));
    }
    for (const bad of [
      '2026-02-30T11:00:00Z',
      '2026-02-29T11:00:00Z', // not a leap year
      '2100-02-29T11:00:00Z', // divisible by 100, not 400
      '2026-04-31T11:00:00Z',
      '2026-13-01T11:00:00Z',
      '2026-00-10T11:00:00Z',
      '2026-12-00T11:00:00Z',
      '2026-12-05T24:00:00Z',
      '2026-12-05T23:60:00Z',
      '2026-12-05T23:59:60Z', // leap second
      '2026-12-05T10:00:00+24:00',
      '2026-12-05T10:00:00+03:60',
    ]) {
      expect(parseRfc3339(bad)).toBeUndefined();
    }
  });

  it('a repeated turn_id: the first valid entry wins, later ones are dropped', () => {
    const turns = parseTurns([
      { turn_id: 'bad id' },
      listing({ turn_id: 't-dup' }, { ids: ['ap-first'] }),
      listing({ turn_id: 't-dup', state: 'done' }, { ids: ['ap-second'] }),
      listing({ turn_id: 't-other' }, { ids: ['ap-third'] }),
    ])!;
    expect(turns.map((t) => [t.turnId, t.running, t.ids[0]])).toEqual([
      ['t-dup', true, 'ap-first'],
      ['t-other', true, 'ap-third'],
    ]);
  });

  it('keeps only decision fields and drops untrusted ids', () => {
    const [turn] = parseTurns([listing()])!;
    expect(turn).toEqual({
      turnId: 'turn-ap-1',
      running: true,
      conversationId: '1',
      watchers: 0,
      count: 1,
      since: Date.parse('2026-12-05T09:58:00.123Z'),
      ids: ['ap-1a2b3c4d5e6f7a8b'],
    });
    expect(parseTurns({})).toBeUndefined();
    expect(parseTurns([listing({ watchers: -1 })])![0].watchers).toBeUndefined();
    expect(parseTurns([listing({ watchers: '0' })])![0].watchers).toBeUndefined();
  });

  it('stops reading a body larger than the limit, even without content-length', async () => {
    const stream = new ReadableStream<Uint8Array>({
      pull(controller) { controller.enqueue(new Uint8Array(4096).fill(32)); },
    });
    const result = await readGatewayTurns(() => Promise.resolve(new Response(stream)), 'http://x', {}, { maxBytes: 64 * 1024, timeoutMs: 1000 });
    expect(result).toEqual({ ok: false, reason: 'too_large' });
  });
});
