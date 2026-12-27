import { Logger } from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import { DevicesService } from '../devices/devices.service';
import { ApprovalPushService } from './approval-push.service';
import { PUSH_DEFAULTS, pushConfigFromEnv, type PushConfig } from './push-config';
import type {
  PushNotification,
  PushSendResult,
  PushSender,
  Scheduler,
} from './push.types';

// H7.3b-2: an Apple key set up from the UI turns approvals / notices on once a
// phone is registered; the env-built APNs path still needs its explicit switch.

class UiSender implements PushSender {
  configured = true;
  fromSettings = true;
  calls: PushNotification[] = [];
  private listeners = new Set<() => void>();
  async send(_t: unknown, n: PushNotification): Promise<PushSendResult> {
    this.calls.push(n);
    return 'sent';
  }
  onChange(listener: () => void) {
    this.listeners.add(listener);
    return () => void this.listeners.delete(listener);
  }
  fire() {
    for (const l of this.listeners) l();
  }
}

class FakeScheduler implements Scheduler {
  pending: Array<{ fn: () => void; handle: number }> = [];
  private next = 1;
  schedule(fn: () => void) {
    const handle = this.next++;
    this.pending.push({ fn, handle });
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

describe('ApprovalPushService with an Apple key from the UI', () => {
  let db: DrizzleDb;
  let devices: DevicesService;
  let sender: UiSender;
  let scheduler: FakeScheduler;
  let services: ApprovalPushService[];
  const fetchMock = jest.fn(() =>
    Promise.resolve(new Response(JSON.stringify([]), { status: 200 })),
  );

  beforeEach(() => {
    jest.spyOn(Logger.prototype, 'log').mockImplementation(() => undefined);
    jest.spyOn(Logger.prototype, 'warn').mockImplementation(() => undefined);
    db = createDb(':memory:');
    devices = new DevicesService(db);
    sender = new UiSender();
    scheduler = new FakeScheduler();
    services = [];
    fetchMock.mockClear();
  });
  afterEach(() => {
    for (const s of services) s.onModuleDestroy();
    jest.restoreAllMocks();
    db.$client.close();
  });

  function make(config: Partial<PushConfig> = {}) {
    const service = new ApprovalPushService(
      devices,
      db,
      sender,
      fetchMock as never,
      () => Date.now(),
      scheduler,
      { ...PUSH_DEFAULTS, ...config },
      () => Date.now(),
      undefined,
      undefined,
    );
    services.push(service);
    return service;
  }

  function phone() {
    const enrolled = devices.enroll({
      code: devices.createEnrollment().code,
      name: 'Cihaz',
      platform: 'ios',
    });
    devices.setOwnPushToken(enrolled.device.id, {
      provider: 'apns',
      environment: 'sandbox',
      token: 'a1'.repeat(32),
    });
    return enrolled.device.id;
  }

  it('key from the UI + a phone: the chain runs without any env switch', () => {
    phone();
    make({}).onModuleInit();
    expect(scheduler.pending).toHaveLength(1);
  });

  it('key from the UI, no phone yet: quiet; a token registration starts the chain', () => {
    make({}).onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
    phone();
    expect(scheduler.pending).toHaveLength(1);
  });

  it('the key set up later (no restart) starts the chain, clearing it ends it', async () => {
    sender.configured = false;
    phone();
    make({}).onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
    sender.configured = true;
    sender.fire();
    expect(scheduler.pending).toHaveLength(1);
    sender.configured = false;
    await scheduler.fire();
    expect(scheduler.pending).toHaveLength(0);
  });

  it('the last phone going ends the chain', async () => {
    const id = phone();
    make({}).onModuleInit();
    expect(scheduler.pending).toHaveLength(1);
    devices.clearOwnPushToken(id);
    await scheduler.fire();
    expect(scheduler.pending).toHaveLength(0);
  });

  it('AMADEUS_PUSH_APPROVALS=0 and AMADEUS_PUSH_NOTICES=0 turn it off', () => {
    phone();
    make(
      pushConfigFromEnv({ AMADEUS_PUSH_APPROVALS: '0', AMADEUS_PUSH_NOTICES: '0' }),
    ).onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
  });

  it('a sender built from the environment still needs its switch', () => {
    sender.fromSettings = false;
    phone();
    make({}).onModuleInit();
    expect(scheduler.pending).toHaveLength(0);
    make({ enabled: true }).onModuleInit();
    expect(scheduler.pending).toHaveLength(1);
  });
});
