import {
  BadRequestException,
  ForbiddenException,
  NotFoundException,
} from '@nestjs/common';
import { createDb, type DrizzleDb } from '../db/client';
import type { RequestIdentity } from '../devices/auth-identity';
import { EventsService } from '../events/events.service';
import { EnvironmentsService, ONLINE_WINDOW_MS } from './environments.service';

describe('EnvironmentsService', () => {
  let db: DrizzleDb;
  let service: EnvironmentsService;
  let events: EventsService;
  const t0 = new Date('2026-09-16T10:00:00.000Z');
  const laptop: RequestIdentity = {
    kind: 'device',
    id: 'dev-laptop',
    name: 'MacBook',
  };
  const phone: RequestIdentity = {
    kind: 'device',
    id: 'dev-phone',
    name: 'Phone',
  };
  const legacy: RequestIdentity = {
    kind: 'legacy',
    id: 'legacy',
    name: 'legacy',
  };
  const caps = {
    brands: [{ brand: 'claude', account_id: 'claude-1', logged_in: true }],
    ollama: true,
  };

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    service = new EnvironmentsService(db, events);
  });

  it('registers an environment bound to the registering device and reports it online', () => {
    const view = service.register(
      'ada-macbook',
      {
        name: 'Ada MacBook',
        kind: 'pc',
        gateway_version: '0.9',
        capabilities: caps,
      },
      laptop,
      t0,
    );
    expect(view).toMatchObject({
      id: 'ada-macbook',
      kind: 'pc',
      device_id: 'dev-laptop',
      gateway_version: '0.9',
      capabilities: caps,
      online: true,
    });
    expect(view.registered_at).toEqual(t0);
    expect(service.list(t0)).toHaveLength(1);
  });

  it('goes offline when the heartbeat window passes and back online on a heartbeat', () => {
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: {} },
      legacy,
      t0,
    );
    // Whole seconds: the timestamp column stores seconds, so +1 ms would round away.
    const later = new Date(t0.getTime() + ONLINE_WINDOW_MS + 1000);
    expect(service.get('vps-1', later).online).toBe(false);
    const beat = service.heartbeat('vps-1', {}, legacy, later);
    expect(beat.online).toBe(true);
    expect(beat.last_heartbeat_at).toEqual(later);
  });

  it('a heartbeat may update capabilities, and keeps them when it does not', () => {
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: { ollama: false } },
      legacy,
      t0,
    );
    expect(service.heartbeat('vps-1', {}, legacy, t0).capabilities).toEqual({
      ollama: false,
    });
    expect(
      service.heartbeat('vps-1', { capabilities: { ollama: true } }, legacy, t0)
        .capabilities,
    ).toEqual({ ollama: true });
  });

  it('re-registration from the same device updates; from another device is refused', () => {
    service.register(
      'ada-macbook',
      { name: 'Old name', kind: 'pc', capabilities: {} },
      laptop,
      t0,
    );
    const updated = service.register(
      'ada-macbook',
      { name: 'New name', kind: 'pc', capabilities: {} },
      laptop,
      t0,
    );
    expect(updated.name).toBe('New name');
    expect(() =>
      service.register(
        'ada-macbook',
        { name: 'Hijack', kind: 'pc', capabilities: {} },
        phone,
        t0,
      ),
    ).toThrow(ForbiddenException);
    expect(() => service.heartbeat('ada-macbook', {}, phone, t0)).toThrow(
      ForbiddenException,
    );
    expect(() => service.remove('ada-macbook', phone)).toThrow(
      ForbiddenException,
    );
  });

  it('an operator-registered record (device_id null) is off limits to every device', () => {
    // The default deployment path: the gateway registers with the shared
    // AMADEUS_TASKS_TOKEN, so device_id stays null. A stolen phone token
    // must not be able to adopt, poison or delete it (Sonnet review P1).
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: { ok: true } },
      legacy,
      t0,
    );
    expect(() =>
      service.register(
        'vps-1',
        { name: 'VPS', kind: 'vps', capabilities: {} },
        phone,
        t0,
      ),
    ).toThrow(ForbiddenException);
    expect(() =>
      service.heartbeat(
        'vps-1',
        { capabilities: { poisoned: true } },
        phone,
        t0,
      ),
    ).toThrow(ForbiddenException);
    expect(() => service.remove('vps-1', phone)).toThrow(ForbiddenException);
    const view = service.get('vps-1', t0);
    expect(view.device_id).toBeNull();
    expect(view.capabilities).toEqual({ ok: true });
    expect(service.heartbeat('vps-1', {}, legacy, t0).online).toBe(true);
    service.remove('vps-1', legacy);
    expect(service.list(t0)).toHaveLength(0);
  });

  it('a heartbeat with capabilities: null keeps the stored value; gateway_version is length-capped', () => {
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: { ok: true } },
      legacy,
      t0,
    );
    expect(
      service.heartbeat(
        'vps-1',
        { capabilities: null as unknown as Record<string, unknown> },
        legacy,
        t0,
      ).capabilities,
    ).toEqual({ ok: true });
    expect(() =>
      service.register(
        'vps-2',
        {
          name: 'VPS',
          kind: 'vps',
          gateway_version: 'v'.repeat(65),
          capabilities: {},
        },
        legacy,
        t0,
      ),
    ).toThrow(BadRequestException);
  });

  it('a legacy re-registration keeps the device binding instead of clearing it', () => {
    service.register(
      'ada-macbook',
      { name: 'MacBook', kind: 'pc', capabilities: {} },
      laptop,
      t0,
    );
    const view = service.register(
      'ada-macbook',
      { name: 'MacBook', kind: 'pc', capabilities: {} },
      legacy,
      t0,
    );
    expect(view.device_id).toBe('dev-laptop');
  });

  it('validates id, kind, name and capabilities', () => {
    const ok = { name: 'x', kind: 'pc', capabilities: {} };
    expect(() => service.register('Bad ID', ok, legacy, t0)).toThrow(
      BadRequestException,
    );
    expect(() => service.register('-leading', ok, legacy, t0)).toThrow(
      BadRequestException,
    );
    expect(() =>
      service.register('ok', { ...ok, kind: 'cloud' }, legacy, t0),
    ).toThrow(BadRequestException);
    expect(() =>
      service.register('ok', { ...ok, name: '   ' }, legacy, t0),
    ).toThrow(BadRequestException);
    expect(() =>
      service.register(
        'ok',
        { ...ok, capabilities: [] as unknown as Record<string, unknown> },
        legacy,
        t0,
      ),
    ).toThrow(BadRequestException);
    expect(() =>
      service.register(
        'ok',
        {
          ...ok,
          capabilities: undefined as unknown as Record<string, unknown>,
        },
        legacy,
        t0,
      ),
    ).toThrow(BadRequestException);
    expect(() => service.heartbeat('missing', {}, legacy, t0)).toThrow(
      NotFoundException,
    );
  });

  // --- Amadeus#27 6a-4: change log ---

  it('records registration, real capability changes and removal - but not plain heartbeats', () => {
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: { ollama: false } },
      legacy,
      t0,
    );
    // Inside the online window, same capabilities: nothing a client cannot
    // work out for itself, so no event.
    service.heartbeat('vps-1', {}, legacy, new Date(t0.getTime() + 30_000));
    service.heartbeat(
      'vps-1',
      { capabilities: { ollama: false } },
      legacy,
      new Date(t0.getTime() + 60_000),
    );
    expect(events.since(0).events).toHaveLength(1);

    service.heartbeat(
      'vps-1',
      { capabilities: { ollama: true } },
      legacy,
      new Date(t0.getTime() + 90_000),
    );
    // Back after a silence: the environment went offline in every client's
    // view and must be seen to return.
    const afterGap = new Date(t0.getTime() + 90_000 + ONLINE_WINDOW_MS + 1000);
    service.heartbeat('vps-1', {}, legacy, afterGap);
    service.remove('vps-1', legacy);

    expect(events.since(0).events.map((e) => [e.collection, e.entity_id, e.kind])).toEqual([
      ['environments', 'vps-1', 'created'],
      ['environments', 'vps-1', 'updated'],
      ['environments', 'vps-1', 'updated'],
      ['environments', 'vps-1', 'deleted'],
    ]);
  });

  it('re-registration records an update, and a refused one records nothing', () => {
    service.register(
      'ada-macbook',
      { name: 'MacBook', kind: 'pc', capabilities: {} },
      laptop,
      t0,
    );
    service.register(
      'ada-macbook',
      { name: 'Renamed', kind: 'pc', capabilities: {} },
      laptop,
      t0,
    );
    const after = events.head();
    expect(() =>
      service.register(
        'ada-macbook',
        { name: 'Hijack', kind: 'pc', capabilities: {} },
        phone,
        t0,
      ),
    ).toThrow(ForbiddenException);
    expect(events.head()).toBe(after);
    expect(events.since(0).events.map((e) => e.kind)).toEqual([
      'created',
      'updated',
    ]);
  });

  it('remove deletes and a later heartbeat is a 404', () => {
    service.register(
      'vps-1',
      { name: 'VPS', kind: 'vps', capabilities: {} },
      legacy,
      t0,
    );
    service.remove('vps-1', legacy);
    expect(service.list(t0)).toHaveLength(0);
    expect(() => service.heartbeat('vps-1', {}, legacy, t0)).toThrow(
      NotFoundException,
    );
  });

  // Amadeus#27 6d-2: assertMayActAsEnvironment governs who may retrieve a
  // project's raw GitHub clone credential - deliberately stricter than
  // assertOwner (which registration/heartbeat/remove use, and which lets a
  // person's own session or a reviewer phone through so they can manage
  // the record from the dashboard).
  describe('assertMayActAsEnvironment', () => {
    const user: RequestIdentity = { kind: 'user', id: 'u1', name: 'Ada' };
    const reviewer: RequestIdentity = {
      kind: 'reviewer',
      id: 'reviewer',
      name: 'reviewer',
    };

    it('throws NotFoundException for an unregistered environment id', () => {
      expect(() =>
        service.assertMayActAsEnvironment('ghost', legacy),
      ).toThrow(NotFoundException);
    });

    it('allows the legacy machine secret for an operator-registered environment', () => {
      service.register(
        'vps-1',
        { name: 'VPS', kind: 'vps', capabilities: {} },
        legacy,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('vps-1', legacy),
      ).not.toThrow();
    });

    it('allows the device actually paired to the environment', () => {
      service.register(
        'ada-macbook',
        { name: 'MacBook', kind: 'pc', capabilities: {} },
        laptop,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('ada-macbook', laptop),
      ).not.toThrow();
    });

    it('rejects a different device, even one that is itself a registered environment elsewhere', () => {
      service.register(
        'ada-macbook',
        { name: 'MacBook', kind: 'pc', capabilities: {} },
        laptop,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('ada-macbook', phone),
      ).toThrow(ForbiddenException);
    });

    it('rejects a device for an operator-registered (device_id null) environment', () => {
      service.register(
        'vps-1',
        { name: 'VPS', kind: 'vps', capabilities: {} },
        legacy,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('vps-1', phone),
      ).toThrow(ForbiddenException);
    });

    it("rejects a person's own login session, even for an environment it can otherwise manage", () => {
      service.register(
        'ada-macbook',
        { name: 'MacBook', kind: 'pc', capabilities: {} },
        user,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('ada-macbook', user),
      ).toThrow(ForbiddenException);
    });

    it('allows a trusted internal local identity', () => {
      const local: RequestIdentity = { kind: 'local', id: 'local', name: 'local' };
      service.register(
        'vps-1',
        { name: 'VPS', kind: 'vps', capabilities: {} },
        legacy,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('vps-1', local),
      ).not.toThrow();
    });

    it('rejects a paired reviewer phone', () => {
      service.register(
        'vps-1',
        { name: 'VPS', kind: 'vps', capabilities: {} },
        legacy,
        t0,
      );
      expect(() =>
        service.assertMayActAsEnvironment('vps-1', reviewer),
      ).toThrow(ForbiddenException);
    });
  });
});
