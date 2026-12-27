import { BadRequestException, UnauthorizedException } from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { createDb, type DrizzleDb } from '../db/client';
import { deviceEnrollments, devices } from '../db/schema';
import { DevicesService } from './devices.service';

describe('DevicesService', () => {
  let db: DrizzleDb;
  let service: DevicesService;

  beforeEach(() => {
    db = createDb(':memory:');
    service = new DevicesService(db);
  });

  function issue(now = new Date('2026-01-01T00:00:00.000Z')) {
    const enrollment = service.createEnrollment(now);
    const enrolled = service.enroll(
      {
        code: enrollment.code,
        name: "Ada'nin telefonu",
        platform: 'ios',
      },
      now,
    );
    return { ...enrolled, code: enrollment.code };
  }

  it('issues a human-safe, ten-minute, single-use enrollment code', () => {
    const now = new Date('2026-01-01T00:00:00.000Z');
    const enrollment = service.createEnrollment(now);

    expect(enrollment.code).toMatch(/^[A-HJ-NP-Z2-9]{8}$/);
    expect(enrollment.expires_at.getTime() - now.getTime()).toBe(10 * 60_000);
    service.enroll(
      { code: enrollment.code, name: 'Phone', platform: 'android' },
      now,
    );
    expect(() =>
      service.enroll(
        { code: enrollment.code, name: 'Second', platform: 'android' },
        now,
      ),
    ).toThrow(UnauthorizedException);
  });

  it('stores only a SHA-256 digest and authenticates the generated token', () => {
    const enrolled = issue();
    const row = db
      .select()
      .from(devices)
      .where(eq(devices.id, enrolled.device.id))
      .get()!;

    expect(enrolled.token).toMatch(
      new RegExp(`^amd_${enrolled.device.id}_[A-Za-z0-9_-]{43}$`),
    );
    expect(row.token_hash).toMatch(/^[a-f0-9]{64}$/);
    expect(JSON.stringify(row)).not.toContain(enrolled.token);
    expect(service.authenticateDeviceToken(enrolled.token)).toMatchObject({
      kind: 'device',
      id: enrolled.device.id,
      name: "Ada'nin telefonu",
    });
  });

  it('rejects malformed, unknown, and revoked device tokens', () => {
    const enrolled = issue();
    expect(service.authenticateDeviceToken('amd_broken')).toBeUndefined();
    expect(
      service.authenticateDeviceToken(`amd_aaaaaaaaaaaaaaaa_${'A'.repeat(43)}`),
    ).toBeUndefined();

    service.revoke(enrolled.device.id);
    expect(service.authenticateDeviceToken(enrolled.token)).toBeUndefined();
  });

  it('updates last_seen_at at most once per minute', () => {
    const enrolled = issue();
    const firstSeen = new Date('2026-01-01T00:01:00.000Z');
    service.authenticateDeviceToken(enrolled.token, firstSeen);
    service.authenticateDeviceToken(
      enrolled.token,
      new Date('2026-01-01T00:01:30.000Z'),
    );
    expect(
      db.select().from(devices).where(eq(devices.id, enrolled.device.id)).get()
        ?.last_seen_at,
    ).toEqual(firstSeen);

    const nextSeen = new Date('2026-01-01T00:02:00.000Z');
    service.authenticateDeviceToken(enrolled.token, nextSeen);
    expect(
      db.select().from(devices).where(eq(devices.id, enrolled.device.id)).get()
        ?.last_seen_at,
    ).toEqual(nextSeen);
  });

  it('burns active codes after five failed guesses', () => {
    const now = new Date('2026-01-01T00:00:00.000Z');
    const enrollment = service.createEnrollment(now);
    for (let attempt = 0; attempt < 5; attempt += 1) {
      expect(() =>
        service.enroll(
          { code: 'ZZZZZZZZ', name: 'Attacker', platform: 'other' },
          now,
        ),
      ).toThrow(UnauthorizedException);
    }

    expect(() =>
      service.enroll(
        { code: enrollment.code, name: 'Phone', platform: 'ios' },
        now,
      ),
    ).toThrow(UnauthorizedException);
    expect(
      db
        .select()
        .from(deviceEnrollments)
        .where(eq(deviceEnrollments.code, enrollment.code))
        .get(),
    ).toMatchObject({ failed_attempts: 5, used_at: now });
  });

  it('does not distinguish an expired code from a missing code', () => {
    const createdAt = new Date('2026-01-01T00:00:00.000Z');
    const enrollment = service.createEnrollment(createdAt);
    const attemptAt = new Date('2026-01-01T00:11:00.000Z');
    const messages: string[] = [];

    for (const code of [enrollment.code, 'ZZZZZZZZ']) {
      try {
        service.enroll({ code, name: 'Phone', platform: 'ios' }, attemptAt);
      } catch (error) {
        messages.push((error as UnauthorizedException).message);
      }
    }
    expect(messages).toEqual([
      'Geçersiz veya süresi dolmuş eşleştirme kodu',
      'Geçersiz veya süresi dolmuş eşleştirme kodu',
    ]);
  });

  it('validates device names and platforms and counts bad payloads', () => {
    const now = new Date('2026-01-01T00:00:00.000Z');
    const enrollment = service.createEnrollment(now);
    expect(() =>
      service.enroll(
        { code: enrollment.code, name: '', platform: 'watch' },
        now,
      ),
    ).toThrow(BadRequestException);
    expect(
      db
        .select()
        .from(deviceEnrollments)
        .where(eq(deviceEnrollments.code, enrollment.code))
        .get()?.failed_attempts,
    ).toBe(1);
  });

  it('never exposes token_hash from list or rename responses', () => {
    const enrolled = issue();
    expect(service.list()[0]).not.toHaveProperty('token_hash');
    expect(
      service.rename(enrolled.device.id, { name: 'Renamed phone' }),
    ).not.toHaveProperty('token_hash');
  });
});
