import { Logger } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { chatSessions } from '../db/schema';
import { DevicesService } from '../devices/devices.service';
import type { ChangeEventView } from '../events/events.service';
import { ApprovalPushService } from './approval-push.service';
import { PUSH_DEFAULTS, pushConfigFromEnv, type PushConfig } from './push-config';
import {
  APPROVAL_NOTIFICATION_TEXT,
  NOTICE_NOTIFICATION_TEXT,
  UnconfiguredPushSender,
  type PushNotification,
  type PushSendMeta,
  type PushSendResult,
  type PushSender,
  type PushTarget,
  type PushTelegramChannel,
  type Scheduler,
} from './push.types';

const T0 = Date.parse('2026-12-13T10:00:00.000Z');
const SEC = 1000;
const MIN = 60 * SEC;
const IOS_TOKEN = 'a1'.repeat(32);
const SECRET_TEXT = 'GIZLI-HABER-METNI rm -rf /srv/proje';
const CHAT_TITLE = 'Müşteri X sözleşme taslağı';

class FakeSender implements PushSender {
  configured = true;
  calls: Array<{ target: PushTarget; notification: PushNotification; meta?: PushSendMeta }> = [];
  result: PushSendResult = 'sent';
  async send(target: PushTarget, notification: PushNotification, meta?: PushSendMeta) {
    this.calls.push({ target, notification, meta });
    return this.result;
  }
}

class FakeTelegram implements PushTelegramChannel {
  available = true;
  sent: PushNotification[] = [];
  result: 'sent' | 'failed' = 'sent';
  private listeners = new Set<() => void>();
  async send(notification: PushNotification) {
    this.sent.push(notification);
    return this.result;
  }
  onChange(listener: () => void) {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  }
  setAvailable(value: boolean) {
    this.available = value;
    for (const l of this.listeners) l();
  }
}

class FakeEvents {
  private listeners = new Set<(e: ChangeEventView) => void>();
  subscribe(listener: (e: ChangeEventView) => void) {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  }
  emit(entityId: string, kind: ChangeEventView['kind'] = 'delivered', collection: ChangeEventView['collection'] = 'chat_sessions') {
    const event = { id: 1, collection, entity_id: entityId, kind, created_at: new Date(T0) };
    for (const l of this.listeners) l(event);
  }
  count() {
    return this.listeners.size;
  }
}

class FakeScheduler implements Scheduler {
  pending: Array<{ fn: () => void; delayMs: number; handle: number }> = [];
  private next = 1;
  schedule(fn: () => void, delayMs: number) {
    const handle = this.next++;
    this.pending.push({ fn, delayMs, handle });
    return handle;
  }
  cancel(handle: unknown) {
    this.pending = this.pending.filter((p) => p.handle !== handle);
  }
  async fire() {
    const job = this.pending.shift();
    if (!job) throw new Error('no timer pending');
    job.fn();
    for (let i = 0; i < 20; i += 1) await Promise.resolve();
    await new Promise((resolve) => setImmediate(resolve));
  }
}

function approvalListing(over: Record<string, unknown> = {}) {
  return {
    turn_id: 'turn-ap-1',
    conversation_id: '1',
    state: 'running',
    title: CHAT_TITLE,
    awaiting_approval: {
      count: 1,
      kinds: ['Bash'],
      since: '2026-12-13T09:58:00.000Z',
      ids: ['ap-1a2b3c4d5e6f7a8b'],
      command: SECRET_TEXT,
    },
    watchers: 0,
    ...over,
  };
}

function noticeListing(over: Record<string, unknown> = {}, noticeAt = '2026-12-13T09:59:30.000Z') {
  return {
    turn_id: 'turn-nt-1',
    conversation_id: '1',
    state: 'running',
    title: CHAT_TITLE,
    awaiting_approval: { count: 0, kinds: [] },
    watchers: 0,
    last_notice: { id: 'nt-1a2b3c', at: noticeAt },
    text: SECRET_TEXT,
    ...over,
  };
}

const json = (body: unknown) => Promise.resolve(new Response(JSON.stringify(body), { status: 200 }));

describe('ApprovalPushService channels (APNs + Telegram) and agent notices', () => {
  let db: DrizzleDb;
  let devices: DevicesService;
  let sender: FakeSender;
  let telegram: FakeTelegram;
  let events: FakeEvents;
  let scheduler: FakeScheduler;
  let fetchMock: jest.Mock;
  let now: number;
  let services: ApprovalPushService[];

  beforeEach(() => {
    jest.spyOn(Logger.prototype, 'log').mockImplementation(() => undefined);
    jest.spyOn(Logger.prototype, 'warn').mockImplementation(() => undefined);
    db = createDb(':memory:');
    devices = new DevicesService(db);
    sender = new FakeSender();
    telegram = new FakeTelegram();
    events = new FakeEvents();
    scheduler = new FakeScheduler();
    fetchMock = jest.fn(() => json([]));
    now = T0;
    services = [];
    db.insert(chatSessions)
      .values({ brand: 'claude', cli_session_id: 'cli-1', title: CHAT_TITLE, created_at: new Date(T0), updated_at: new Date(T0) } as never)
      .run();
  });
  afterEach(() => {
    for (const s of services) s.onModuleDestroy();
    jest.restoreAllMocks();
    db.$client.close();
  });

  function make(config: Partial<PushConfig> = {}, opts: { sender?: PushSender; telegram?: PushTelegramChannel | undefined } = {}) {
    const service = new ApprovalPushService(
      devices,
      db,
      opts.sender ?? sender,
      fetchMock,
      () => now,
      scheduler,
      { ...PUSH_DEFAULTS, ...config },
      () => now,
      'telegram' in opts ? opts.telegram : telegram,
      events as never,
    );
    services.push(service);
    return service;
  }

  function phone(token = IOS_TOKEN) {
    const enrolled = devices.enroll({ code: devices.createEnrollment().code, name: 'Cihaz', platform: 'ios' });
    devices.setOwnPushToken(enrolled.device.id, { provider: 'apns', environment: 'sandbox', token });
  }

  async function warmed(service: ApprovalPushService) {
    fetchMock.mockImplementationOnce(() => json([]));
    await service.pollOnce();
  }

  describe('approvals through channels', () => {
    const ON = { enabled: true };

    it('both channels on: both get the same fixed text', async () => {
      phone();
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls).toHaveLength(1);
      expect(telegram.sent).toHaveLength(1);
      for (const n of [sender.calls[0].notification, telegram.sent[0]]) {
        expect(n.title).toBe(APPROVAL_NOTIFICATION_TEXT.title);
        const text = JSON.stringify(n);
        expect(text).not.toContain('rm -rf');
        expect(text).not.toContain(CHAT_TITLE);
        expect(text).not.toContain('ap-1a2b');
      }
    });

    it('the APNs collapse id is derived and leaks nothing', async () => {
      phone();
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      await service.pollOnce();
      const id = sender.calls[0].meta?.collapseId ?? '';
      expect(id).toMatch(/^ap-[0-9a-f]{24}$/);
      expect(id).not.toContain('1a2b3c');
    });

    it('one channel failing while the other sent counts as sent, once', async () => {
      phone();
      sender.result = 'failed';
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      await service.pollOnce();
      now += 10 * MIN;
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(1);
      expect(sender.calls).toHaveLength(1);
    });

    it('telegram failing while APNs sent counts as sent too', async () => {
      phone();
      telegram.result = 'failed';
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      await service.pollOnce();
      now += 10 * MIN;
      await service.pollOnce();
      expect(sender.calls).toHaveLength(1);
      expect(telegram.sent).toHaveLength(1);
    });

    it('both failing is a failed attempt: retried later, nothing counted as delivered', async () => {
      phone();
      sender.result = 'failed';
      telegram.result = 'failed';
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      await service.pollOnce();
      now += 2 * MIN;
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(2);
      expect(sender.calls).toHaveLength(2);
    });

    it('telegram alone (no devices): approvals are on without the env flag', async () => {
      const service = make({});
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(1);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(telegram.sent).toHaveLength(1);
    });

    it('AMADEUS_PUSH_APPROVALS=0 keeps approvals off even with telegram; notices stay on', async () => {
      const service = make(pushConfigFromEnv({ AMADEUS_PUSH_APPROVALS: '0' }));
      fetchMock.mockImplementation(() => json([approvalListing(), noticeListing()]));
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing(), noticeListing()]));
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(telegram.sent.map((n) => n.title)).toEqual([NOTICE_NOTIFICATION_TEXT.title]);
    });

    it('both flags 0: disabled, no request', async () => {
      const service = make(pushConfigFromEnv({ AMADEUS_PUSH_APPROVALS: '0', AMADEUS_PUSH_NOTICES: '0' }));
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(0);
      expect(await service.pollOnce()).toEqual({ kind: 'disabled' });
      expect(fetchMock).not.toHaveBeenCalled();
    });

    it('no channel at all: no timer, no request, even with the flags on', async () => {
      phone();
      const service = make({ enabled: true, noticesEnabled: true }, { sender: new UnconfiguredPushSender(), telegram: undefined });
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(0);
      expect(fetchMock).not.toHaveBeenCalled();
    });

    it('no channel, flags unset: nothing runs (today\'s default)', async () => {
      telegram.available = false;
      const service = make({}, { sender: new UnconfiguredPushSender() });
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(0);
      expect(await service.pollOnce()).toEqual({ kind: 'disabled' });
      expect(fetchMock).not.toHaveBeenCalled();
    });

    it('configuring telegram later starts the poller; removing it stops the chain', async () => {
      telegram.available = false;
      const service = make({}, { sender: new UnconfiguredPushSender() });
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(0);
      telegram.setAvailable(true);
      expect(scheduler.pending).toHaveLength(1);
      // A second change while running does not stack timers.
      telegram.setAvailable(true);
      expect(scheduler.pending).toHaveLength(1);
      telegram.setAvailable(false);
      await scheduler.fire();
      expect(scheduler.pending).toHaveLength(0);
      telegram.setAvailable(true);
      expect(scheduler.pending).toHaveLength(1);
    });

    it('APNs configured but no phone registered (and no telegram): no timer; it starts with the first push token and stops with the last', async () => {
      telegram.available = false;
      const service = make(ON);
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(0);
      const enrolled = devices.enroll({ code: devices.createEnrollment().code, name: 'Cihaz', platform: 'ios' });
      devices.setOwnPushToken(enrolled.device.id, { provider: 'apns', environment: 'sandbox', token: IOS_TOKEN });
      expect(scheduler.pending).toHaveLength(1);
      // A second registration while running does not stack timers.
      devices.setOwnPushToken(enrolled.device.id, { provider: 'apns', environment: 'sandbox', token: 'b2'.repeat(32) });
      expect(scheduler.pending).toHaveLength(1);
      devices.clearOwnPushToken(enrolled.device.id);
      await scheduler.fire();
      expect(scheduler.pending).toHaveLength(0);
      expect(fetchMock).not.toHaveBeenCalled();
      devices.setOwnPushToken(enrolled.device.id, { provider: 'apns', environment: 'sandbox', token: IOS_TOKEN });
      expect(scheduler.pending).toHaveLength(1);
    });

    it('a revoked last phone also ends the chain, and the module stops listening on destroy', async () => {
      telegram.available = false;
      phone();
      const service = make(ON);
      service.onModuleInit();
      expect(scheduler.pending).toHaveLength(1);
      devices.revoke(devices.list()[0].id);
      await scheduler.fire();
      expect(scheduler.pending).toHaveLength(0);
      service.onModuleDestroy();
      phone('c3'.repeat(32));
      expect(scheduler.pending).toHaveLength(0);
    });

    it('a broken telegram channel (unavailable) is not sent to', async () => {
      telegram.available = false;
      phone();
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing()]));
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(0);
      expect(sender.calls).toHaveLength(1);
    });
  });

  describe('agent notices', () => {
    const ON = { noticesEnabled: true };

    it('unwatched and past the delay: one fixed-text notification per channel, once per notice', async () => {
      phone();
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([noticeListing()]));
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 1 });
      expect(sender.calls).toHaveLength(1);
      expect(telegram.sent).toHaveLength(1);
      for (const n of [sender.calls[0].notification, telegram.sent[0]]) {
        expect(n.title).toBe(NOTICE_NOTIFICATION_TEXT.title);
        expect(n.data).toEqual({ kind: 'agent_notice', href: '/sohbet/1' });
        const text = JSON.stringify(n);
        expect(text).not.toContain('GIZLI-HABER');
        expect(text).not.toContain(CHAT_TITLE);
        expect(text).not.toContain('nt-1a2b3c');
        expect(text).not.toContain('turn-nt');
      }
      expect(sender.calls[0].meta?.collapseId).toMatch(/^nt-[0-9a-f]{24}$/);
      now += 10 * MIN;
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(1);
    });

    it('before the delay nothing; at the delay one', async () => {
      const service = make({ ...ON, noticeDelayMs: 20 * SEC });
      await warmed(service);
      fetchMock.mockImplementation(() => json([noticeListing({}, new Date(T0 - 5 * SEC).toISOString())]));
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(0);
      now += 16 * SEC;
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(1);
    });

    it('someone watching: no notification', async () => {
      const service = make(ON);
      await warmed(service);
      fetchMock.mockImplementation(() => json([noticeListing({ watchers: 1 })]));
      await service.pollOnce();
      now += 5 * MIN;
      await service.pollOnce();
      expect(telegram.sent).toHaveLength(0);
    });

    it('notices have their own quota: a full approval window does not block them, and the reverse', async () => {
      const service = make({ enabled: true, noticesEnabled: true, windowMaxNotifications: 1 });
      await warmed(service);
      fetchMock.mockImplementation(() => json([approvalListing(), noticeListing()]));
      expect(await service.pollOnce()).toEqual({ kind: 'ok', due: 2 });
      expect(telegram.sent.map((n) => n.title).sort()).toEqual(
        [APPROVAL_NOTIFICATION_TEXT.title, NOTICE_NOTIFICATION_TEXT.title].sort(),
      );
    });

    it('the notices flag off alone keeps notices off (APNs only, no telegram)', async () => {
      phone();
      telegram.available = false;
      const service = make({ enabled: true });
      await warmed(service);
      fetchMock.mockImplementation(() => json([noticeListing()]));
      await service.pollOnce();
      expect(sender.calls).toHaveLength(0);
    });
  });

  describe('automation result delivered into a chat (backend event)', () => {
    const ON = { noticesEnabled: true };

    it('sends the fixed notice with a link to that chat, no poll needed', async () => {
      phone();
      const service = make(ON);
      service.onModuleInit();
      events.emit('1');
      await new Promise((resolve) => setImmediate(resolve));
      expect(fetchMock).not.toHaveBeenCalled();
      expect(telegram.sent).toHaveLength(1);
      expect(sender.calls).toHaveLength(1);
      expect(telegram.sent[0]).toEqual({
        title: NOTICE_NOTIFICATION_TEXT.title,
        body: NOTICE_NOTIFICATION_TEXT.body,
        data: { kind: 'agent_notice', href: '/sohbet/1' },
      });
    });

    it('ignores other kinds and collections', async () => {
      const service = make(ON);
      service.onModuleInit();
      events.emit('1', 'updated');
      events.emit('1', 'delivered', 'tasks');
      await new Promise((resolve) => setImmediate(resolve));
      expect(telegram.sent).toHaveLength(0);
    });

    it('same quota rules: 3 per chat, 20 per hour, and a failed send is free', async () => {
      const service = make(ON);
      service.onModuleInit();
      for (let i = 0; i < 5; i += 1) {
        events.emit('1');
        await new Promise((resolve) => setImmediate(resolve));
      }
      expect(telegram.sent).toHaveLength(3);
      telegram.result = 'failed';
      for (let i = 0; i < 4; i += 1) {
        events.emit('2');
        await new Promise((resolve) => setImmediate(resolve));
      }
      expect(telegram.sent).toHaveLength(7);
      telegram.result = 'sent';
      events.emit('2');
      await new Promise((resolve) => setImmediate(resolve));
      expect(telegram.sent).toHaveLength(8);
    });

    it('does nothing when notices are off or no channel exists', async () => {
      const off = make(pushConfigFromEnv({ AMADEUS_PUSH_NOTICES: '0' }));
      off.onModuleInit();
      events.emit('1');
      await new Promise((resolve) => setImmediate(resolve));
      expect(telegram.sent).toHaveLength(0);

      telegram.available = false;
      const none = make({ noticesEnabled: true }, { sender: new UnconfiguredPushSender() });
      none.onModuleInit();
      events.emit('1');
      await new Promise((resolve) => setImmediate(resolve));
      expect(telegram.sent).toHaveLength(0);
    });

    describe('a burst of results while sending is slow', () => {
      const BIG = { noticesEnabled: true, windowMaxNotifications: 1000 };
      const tick = () => new Promise((resolve) => setImmediate(resolve));

      function blockTelegram() {
        let release: () => void = () => undefined;
        const gate = new Promise<void>((resolve) => (release = resolve));
        telegram.send = async (notification: PushNotification) => {
          telegram.sent.push(notification);
          await gate;
          return 'sent';
        };
        return release;
      }

      it('queues at most 32 waiting chats, drops the rest with one warning line', async () => {
        const warn = Logger.prototype.warn as jest.Mock;
        const service = make(BIG);
        service.onModuleInit();
        const release = blockTelegram();
        for (let i = 1; i <= 60; i += 1) events.emit(String(i));
        await tick();
        // One in flight (chat 1) + 32 waiting = 33 in all.
        release();
        for (let i = 0; i < 60; i += 1) await tick();
        expect(telegram.sent).toHaveLength(33);
        const dropLines = warn.mock.calls.filter((c) => /atıldı|düşürüldü|sınır/i.test(String(c[0])));
        expect(dropLines).toHaveLength(1);
        expect(String(dropLines[0][0])).not.toMatch(/\d{3,}/);
      });

      it('merges waiting events of the same chat into one notification', async () => {
        const service = make(BIG);
        service.onModuleInit();
        const release = blockTelegram();
        events.emit('1'); // goes in flight
        await tick();
        for (let i = 0; i < 5; i += 1) events.emit('2');
        events.emit('3');
        release();
        for (let i = 0; i < 20; i += 1) await tick();
        expect(telegram.sent).toHaveLength(3);
      });
    });

    it('stops listening when the module is destroyed', () => {
      const service = make(ON);
      service.onModuleInit();
      expect(events.count()).toBe(1);
      service.onModuleDestroy();
      expect(events.count()).toBe(0);
    });
  });
});
