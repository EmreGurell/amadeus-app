import { NotFoundException, type INestApplication } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { Test } from '@nestjs/testing';
import { eq } from 'drizzle-orm';
import request from 'supertest';
import type { App } from 'supertest/types';
import { AuthService } from '../auth/auth.service';
import { createDb, type DrizzleDb } from '../db/client';
import { devices } from '../db/schema';
import { TasksAuthGuard } from '../tasks/tasks-auth.guard';
import { DevicesController } from './devices.controller';
import { DevicesService } from './devices.service';

// PUSH-2: a device writes only its own push token, through the real guard.
describe('Device push token endpoints', () => {
  const legacy = 'test-legacy-token';
  const TOKEN_A = 'a1'.repeat(32);
  const TOKEN_B = 'b2'.repeat(40);
  let app: INestApplication<App>;
  let db: DrizzleDb;
  let service: DevicesService;
  let owner: string;

  beforeEach(async () => {
    process.env.AMADEUS_TASKS_TOKEN = legacy;
    delete process.env.AMADEUS_LEGACY_TOKEN;
    db = createDb(':memory:');
    service = new DevicesService(db);
    const auth = new AuthService(db);
    owner = auth.setup({ username: 'owner', password: 'correct horse battery' }).token;
    const module = await Test.createTestingModule({
      controllers: [DevicesController],
      providers: [
        { provide: DevicesService, useValue: service },
        { provide: AuthService, useValue: auth },
        { provide: APP_GUARD, useClass: TasksAuthGuard },
      ],
    }).compile();
    module.useLogger(false);
    app = module.createNestApplication();
    await app.init();
  });
  afterEach(async () => {
    delete process.env.AMADEUS_TASKS_TOKEN;
    await app.close();
    db.$client.close();
  });

  function pair(platform = 'ios', name = 'Telefon') {
    const enrolled = service.enroll({ code: service.createEnrollment().code, name, platform });
    return { id: enrolled.device.id, token: enrolled.token };
  }
  const row = (id: string) => db.select().from(devices).where(eq(devices.id, id)).get()!;
  const put = (bearer: string | undefined, body: unknown) => {
    const call = request(app.getHttpServer()).put('/devices/self/push-token');
    if (bearer) void call.set('Authorization', `Bearer ${bearer}`);
    return call.send(body as object);
  };
  const valid = (token = TOKEN_A) => ({ provider: 'apns', environment: 'sandbox', token });

  it('stores the token on the calling device only and never echoes it', async () => {
    const phone = pair();
    const other = pair('android', 'Öbür');
    const response = await put(phone.token, valid()).expect(200);
    expect(response.body).toMatchObject({ push_enabled: true, provider: 'apns', environment: 'sandbox' });
    expect(JSON.stringify(response.body)).not.toContain(TOKEN_A);
    expect(row(phone.id)).toMatchObject({ push_token: TOKEN_A, push_provider: 'apns', push_environment: 'sandbox' });
    expect(row(phone.id).push_updated_at).toBeInstanceOf(Date);
    expect(row(other.id).push_token).toBeNull();
  });

  it('normalizes upper-case hex and accepts longer tokens up to 200 characters', async () => {
    const phone = pair();
    await put(phone.token, valid(TOKEN_A.toUpperCase())).expect(200);
    expect(row(phone.id).push_token).toBe(TOKEN_A);
    await put(phone.token, { ...valid('cd'.repeat(100)), environment: 'production' }).expect(200);
    expect(row(phone.id)).toMatchObject({ push_token: 'cd'.repeat(100), push_environment: 'production' });
  });

  it('refuses callers that are not a paired device: no token, owner session, legacy credential', async () => {
    await put(undefined, valid()).expect(401);
    await put(owner, valid()).expect(403);
    await put(legacy, valid()).expect(403);
    await request(app.getHttpServer()).delete('/devices/self/push-token').set('Authorization', `Bearer ${owner}`).expect(403);
    expect(db.select().from(devices).all().every((device) => device.push_token === null)).toBe(true);
  });

  it('offers no way to address another device: only the caller row changes', async () => {
    const phone = pair();
    const victim = pair('ios', 'Kurban');
    await put(victim.token, valid(TOKEN_B)).expect(200);
    // No path or body field names a device; an id in the body is an unknown field.
    await put(phone.token, { ...valid(), id: victim.id }).expect(400);
    await request(app.getHttpServer()).put(`/devices/${victim.id}/push-token`).set('Authorization', `Bearer ${phone.token}`).send(valid()).expect(404);
    await request(app.getHttpServer()).delete('/devices/self/push-token').set('Authorization', `Bearer ${phone.token}`).expect(200);
    expect(row(victim.id).push_token).toBe(TOKEN_B);
  });

  it('refuses every platform but ios (android has no FCM sender yet), without echoing the token', async () => {
    for (const platform of ['android', 'desktop', 'cli', 'other']) {
      const device = pair(platform);
      const response = await put(device.token, valid()).expect(403);
      expect(response.body.message).toMatch(/ios/);
      expect(JSON.stringify(response.body)).not.toContain(TOKEN_A);
      expect(row(device.id).push_token).toBeNull();
    }
    const ios = pair('ios');
    await put(ios.token, valid()).expect(200);
  });

  it('a non-ios row holding a token (e.g. stored before this rule) is never a push target', async () => {
    const android = pair('android');
    const ios = pair('ios');
    await put(ios.token, valid()).expect(200);
    db.update(devices).set({ push_token: TOKEN_B, push_provider: 'apns', push_environment: 'sandbox' }).where(eq(devices.id, android.id)).run();
    expect(service.pushTargets().map((t) => t.id)).toEqual([ios.id]);
    expect(service.isPushTargetCurrent({ id: android.id, platform: 'android', provider: 'apns', environment: 'sandbox', token: TOKEN_B })).toBe(false);
    // An ios row with a provider other than apns is not a target either.
    db.update(devices).set({ push_provider: 'fcm' }).where(eq(devices.id, ios.id)).run();
    expect(service.pushTargets()).toEqual([]);
  });

  // Finding 1 (deliberate, unchanged): any paired device may revoke any
  // other (single-user model, see the comment in devices.controller.ts), and
  // revoking clears the target's push token. This pins that clearing a token
  // is NOT a separate power: without revoking, one device cannot clear or
  // change another device's token.
  it('without revoking, a device cannot clear or change another device token', async () => {
    const phone = pair('ios', 'Telefon');
    const other = pair('ios', 'Öbür');
    await put(other.token, valid(TOKEN_B)).expect(200);
    const as = (bearer: string) => ({ Authorization: `Bearer ${bearer}` });
    const server = app.getHttpServer();

    await request(server).delete(`/devices/${other.id}/push-token`).set(as(phone.token)).expect(404);
    await request(server).put(`/devices/${other.id}/push-token`).set(as(phone.token)).send(valid()).expect(404);
    await request(server).delete('/devices/self/push-token').set(as(phone.token)).expect(200);
    // Rename takes only `name`; push fields in its body are ignored.
    await request(server)
      .patch(`/devices/${other.id}`)
      .set(as(phone.token))
      .send({ name: 'Yeni', push_token: null, push_provider: null, push_environment: null })
      .expect(200);
    expect(row(other.id)).toMatchObject({ push_token: TOKEN_B, push_provider: 'apns', push_environment: 'sandbox', revoked_at: null });
    // Registering the same token on its own row does not touch the other row either.
    await put(phone.token, valid(TOKEN_B)).expect(200);
    expect(row(other.id)).toMatchObject({ push_token: TOKEN_B, revoked_at: null });
    const listed = await request(server).get('/devices').set(as(phone.token)).expect(200);
    expect(JSON.stringify(listed.body)).not.toContain(TOKEN_B);

    // The one path that clears it is revoke, and then the device is revoked too.
    await request(server).delete(`/devices/${other.id}`).set(as(phone.token)).expect(200);
    expect(row(other.id).push_token).toBeNull();
    expect(row(other.id).revoked_at).toBeInstanceOf(Date);
    await put(other.token, valid(TOKEN_B)).expect(401);
  });

  describe('register vs revoke race (setOwnPushToken)', () => {
    it('a revoked caller writes nothing, 404; another row with the same token is untouched', () => {
      const holder = pair('ios', 'Sahip');
      const caller = pair('ios', 'Çağıran');
      service.setOwnPushToken(holder.id, valid());
      const before = row(holder.id);
      service.revoke(caller.id);
      expect(() => service.setOwnPushToken(caller.id, valid())).toThrow(NotFoundException);
      expect(row(holder.id)).toEqual(before);
      expect(row(caller.id).push_token).toBeNull();
    });

    it('if the own row update touches no row: 404 and push_enabled is not returned', () => {
      const caller = pair('ios', 'Çağıran');
      // Simulates the caller's row changing under the write: its update is skipped (0 rows).
      db.$client.exec(
        `CREATE TRIGGER skip_own BEFORE UPDATE OF push_token ON devices
         WHEN NEW.id = '${caller.id}' AND NEW.push_token IS NOT NULL
         BEGIN SELECT RAISE(IGNORE); END;`,
      );
      let result: unknown;
      expect(() => { result = service.setOwnPushToken(caller.id, valid()); }).toThrow(NotFoundException);
      expect(result).toBeUndefined();
      expect(row(caller.id).push_token).toBeNull();
    });
  });

  it.each([
    ['unknown provider', { ...valid(), provider: 'fcm' }],
    ['unknown environment', { ...valid(), environment: 'staging' }],
    ['missing token', { provider: 'apns', environment: 'sandbox' }],
    ['too short', valid('ab'.repeat(31))],
    ['too long', valid('ab'.repeat(101))],
    ['odd length', valid(`${TOKEN_A}a`)],
    ['not hex', valid('zz'.repeat(32))],
    ['expo token', valid('ExponentPushToken[xxxxxxxxxxxxxxxxxxxxxx]')],
    ['number token', { ...valid(), token: 12345 }],
    ['unknown field', { ...valid(), name: 'x' }],
    ['array body', [valid()]],
  ])('rejects %s with 400 and stores nothing', async (_label, body) => {
    const phone = pair();
    const response = await put(phone.token, body).expect(400);
    expect(JSON.stringify(response.body)).not.toContain(TOKEN_A);
    expect(row(phone.id).push_token).toBeNull();
  });

  it('rejects an oversized body', async () => {
    const phone = pair();
    await put(phone.token, { ...valid(), padding: 'x'.repeat(4000) }).expect(413);
    expect(row(phone.id).push_token).toBeNull();
  });

  it('the same token on a second device never touches the first row; both are push_enabled, one target', async () => {
    const oldPairing = pair('ios', 'Eski eşleşme');
    const newPairing = pair('ios', 'Yeni eşleşme');
    // Registered earlier (push_updated_at has second resolution).
    service.setOwnPushToken(oldPairing.id, valid(), new Date(Date.now() - 60_000));
    const before = row(oldPairing.id);
    const second = await put(newPairing.token, valid()).expect(200);
    expect(second.body.push_enabled).toBe(true);
    expect(row(oldPairing.id)).toEqual(before);
    expect(row(newPairing.id).push_token).toBe(TOKEN_A);

    const list = await request(app.getHttpServer()).get('/devices').set('Authorization', `Bearer ${owner}`).expect(200);
    const enabled = (list.body as Array<{ id: string; push_enabled: boolean }>).filter((d) => d.push_enabled).map((d) => d.id);
    expect(enabled.sort()).toEqual([oldPairing.id, newPairing.id].sort());
    // One phone, one target: the most recently registered row.
    expect(service.pushTargets().map((t) => t.id)).toEqual([newPairing.id]);
  });

  it('same token on two rows: revoking one keeps the other as target; revoking both leaves none', () => {
    const a = pair('ios', 'A');
    const b = pair('ios', 'B');
    service.setOwnPushToken(a.id, valid(), new Date(1_000));
    service.setOwnPushToken(b.id, valid(), new Date(2_000));
    expect(service.pushTargets().map((t) => t.id)).toEqual([b.id]);
    service.revoke(b.id);
    expect(row(a.id).push_token).toBe(TOKEN_A); // only the revoked row lost it
    expect(service.pushTargets().map((t) => t.id)).toEqual([a.id]);
    service.revoke(a.id);
    expect(service.pushTargets()).toEqual([]);
  });

  it('dedupe is per (provider, environment, token); ties go to the smallest id', () => {
    const a = pair('ios', 'A');
    const b = pair('ios', 'B');
    const c = pair('ios', 'C');
    const same = new Date(5_000);
    service.setOwnPushToken(a.id, valid(), same);
    service.setOwnPushToken(b.id, valid(), same);
    service.setOwnPushToken(c.id, { ...valid(), environment: 'production' }, same);
    const targets = service.pushTargets();
    expect(targets).toHaveLength(2);
    expect(targets.find((t) => t.environment === 'sandbox')!.id).toBe([a.id, b.id].sort()[0]);
    expect(targets.find((t) => t.environment === 'production')!.id).toBe(c.id);
  });

  it('dropPushToken clears that token from every row holding it in that environment, and nothing else', () => {
    const a = pair('ios', 'A');
    const b = pair('ios', 'B');
    const prod = pair('ios', 'Prod');
    const other = pair('ios', 'Öbür');
    service.setOwnPushToken(a.id, valid());
    service.setOwnPushToken(b.id, valid());
    service.setOwnPushToken(prod.id, { ...valid(), environment: 'production' });
    service.setOwnPushToken(other.id, valid(TOKEN_B));
    service.dropPushToken({ id: b.id, platform: 'ios', provider: 'apns', environment: 'sandbox', token: TOKEN_A });
    expect(row(a.id).push_token).toBeNull();
    expect(row(b.id).push_token).toBeNull();
    expect(row(prod.id).push_token).toBe(TOKEN_A);
    expect(row(other.id).push_token).toBe(TOKEN_B);
  });

  it('deletes its own token, idempotently', async () => {
    const phone = pair();
    await put(phone.token, valid()).expect(200);
    const del = () => request(app.getHttpServer()).delete('/devices/self/push-token').set('Authorization', `Bearer ${phone.token}`);
    expect((await del().expect(200)).body).toEqual({ push_enabled: false });
    await del().expect(200);
    expect(row(phone.id)).toMatchObject({ push_token: null, push_provider: null, push_environment: null });
  });

  it('revoking a device clears its token, and the revoked device can no longer register', async () => {
    const phone = pair();
    await put(phone.token, valid()).expect(200);
    await request(app.getHttpServer()).delete(`/devices/${phone.id}`).set('Authorization', `Bearer ${owner}`).expect(200);
    expect(row(phone.id).push_token).toBeNull();
    expect(service.pushTargets()).toEqual([]);
    await put(phone.token, valid()).expect(401);
  });

  it('lists push_enabled but never the token, in list, rename and revoke responses', async () => {
    const phone = pair();
    const desktop = pair('desktop', 'Masaüstü');
    await put(phone.token, valid()).expect(200);
    const list = await request(app.getHttpServer()).get('/devices').set('Authorization', `Bearer ${owner}`).expect(200);
    expect(JSON.stringify(list.body)).not.toContain(TOKEN_A);
    const byId = new Map((list.body as Array<{ id: string; push_enabled: boolean }>).map((d) => [d.id, d]));
    expect(byId.get(phone.id)!.push_enabled).toBe(true);
    expect(byId.get(desktop.id)!.push_enabled).toBe(false);
    for (const key of Object.keys(byId.get(phone.id)!)) expect(key).not.toMatch(/^push_(token|provider|environment)/);

    const renamed = await request(app.getHttpServer()).patch(`/devices/${phone.id}`).set('Authorization', `Bearer ${owner}`).send({ name: 'Yeni ad' }).expect(200);
    expect(renamed.body.push_enabled).toBe(true);
    expect(JSON.stringify(renamed.body)).not.toContain(TOKEN_A);
    const revoked = await request(app.getHttpServer()).delete(`/devices/${phone.id}`).set('Authorization', `Bearer ${owner}`).expect(200);
    expect(revoked.body.push_enabled).toBe(false);
  });

  it('pushTargets: only live ios rows with an apns token; isPushTargetCurrent re-reads; dropPushToken clears that exact token only', async () => {
    const ios = pair('ios');
    const ios2 = pair('ios', 'İkinci');
    pair('ios', 'Tokensız');
    await put(ios.token, valid()).expect(200);
    await put(ios2.token, { ...valid(TOKEN_B), environment: 'production' }).expect(200);
    const targets = service.pushTargets();
    expect(targets.map((t) => t.id).sort()).toEqual([ios.id, ios2.id].sort());
    const iosTarget = targets.find((t) => t.id === ios.id)!;
    expect(service.isPushTargetCurrent(iosTarget)).toBe(true);

    // Re-registered with a new token since the list was taken: the old target is stale.
    await put(ios.token, valid('ef'.repeat(32))).expect(200);
    expect(service.isPushTargetCurrent(iosTarget)).toBe(false);
    service.dropPushToken(iosTarget); // the old value: the fresh registration is kept
    expect(row(ios.id).push_token).toBe('ef'.repeat(32));
    service.dropPushToken({ ...iosTarget, token: 'ef'.repeat(32) });
    expect(row(ios.id).push_token).toBeNull();

    const secondTarget = service.pushTargets()[0];
    service.revoke(ios2.id);
    expect(service.isPushTargetCurrent(secondTarget)).toBe(false);
  });
});
