import {
  BadRequestException,
  ForbiddenException,
  Inject,
  Injectable,
  NotFoundException,
  UnauthorizedException,
} from '@nestjs/common';
import { createHash, randomBytes, timingSafeEqual } from 'node:crypto';
import {
  and,
  asc,
  desc,
  eq,
  gt,
  inArray,
  isNotNull,
  isNull,
  lte,
  or,
  sql,
} from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { deviceEnrollments, devices } from '../db/schema';
import type { RequestIdentity } from './auth-identity';

const DEVICE_ID_BYTES = 8;
const TOKEN_SECRET_BYTES = 32;
const ENROLLMENT_CODE_LENGTH = 8;
const ENROLLMENT_TTL_MS = 10 * 60_000;
const LAST_SEEN_INTERVAL_MS = 60_000;
const MAX_ENROLLMENT_FAILURES = 5;
const ENROLLMENT_ALPHABET = 'ABCDEFGHJKLMNPQRSTUVWXYZ23456789';
const INVALID_ENROLLMENT_MESSAGE =
  'Geçersiz veya süresi dolmuş eşleştirme kodu';
const VALID_PLATFORMS = new Set(['ios', 'android', 'desktop', 'cli', 'other']);

// What every device listing/response shows. The push token itself is never
// selected here; a client only learns whether the device can be woken.
const deviceView = {
  id: devices.id,
  name: devices.name,
  platform: devices.platform,
  created_at: devices.created_at,
  last_seen_at: devices.last_seen_at,
  revoked_at: devices.revoked_at,
  push_enabled: sql<boolean>`${devices.push_token} is not null`.mapWith(
    (value: unknown) => value === 1 || value === true,
  ),
};

const NO_PUSH_TOKEN = {
  push_token: null,
  push_provider: null,
  push_environment: null,
  push_updated_at: null,
} as const;

// PUSH-2. Only iPhones can be woken for now: APNs is the only provider.
// Android needs FCM; when that sender exists, add 'android' here together
// with 'fcm' in PUSH_PROVIDERS (and the platform/provider pairing below).
export const PUSH_PLATFORMS = ['ios'] as const;
export const PUSH_PROVIDERS = new Set(['apns']);
const PUSH_PLATFORM_MESSAGE =
  'Push kaydı şimdilik yalnız ios cihazlar için var (APNs); bu platform desteklenmiyor';
export const PUSH_ENVIRONMENTS = new Set(['sandbox', 'production']);
const PUSH_BODY_KEYS = new Set(['provider', 'environment', 'token']);
// APNs device tokens are 32 bytes (64 hex) today, but Apple documents them
// as opaque and variable-length ("don't hardcode the size"). 64..200 hex
// characters, whole bytes, keeps room for growth while rejecting anything
// that is plainly not a device token (an Expo token, a JWT, a path).
const APNS_TOKEN = /^(?:[0-9a-f]{2}){32,100}$/;
export const PUSH_BODY_MAX_BYTES = 1024;

export interface PushTokenInput {
  provider: 'apns';
  environment: 'sandbox' | 'production';
  token: string;
}

// The sender's view of a device. Only the push module asks for this; it is
// never part of an HTTP response.
export interface PushTargetRow {
  id: string;
  platform: string;
  provider: string;
  environment: string;
  token: string;
}

export interface EnrollDeviceInput {
  code: string;
  name: string;
  platform: string;
}

export interface PatchDeviceInput {
  name: string;
}

function tokenHash(token: string): string {
  // Device tokens are high-entropy random values, not user passwords. SHA-256
  // is appropriate here; bcrypt/argon would only make every request costly.
  return createHash('sha256').update(token).digest('hex');
}

function enrollmentCode(): string {
  let code = '';
  while (code.length < ENROLLMENT_CODE_LENGTH) {
    for (const byte of randomBytes(ENROLLMENT_CODE_LENGTH)) {
      code += ENROLLMENT_ALPHABET[byte % ENROLLMENT_ALPHABET.length];
      if (code.length === ENROLLMENT_CODE_LENGTH) break;
    }
  }
  return code;
}

@Injectable()
export class DevicesService {
  private readonly pushListeners = new Set<() => void>();

  private readonly revokeListeners = new Set<(id: string) => void>();

  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  // A revoked phone also loses what it has open right now (the phone link).
  onRevoke(listener: (id: string) => void): () => void {
    this.revokeListeners.add(listener);
    return () => {
      this.revokeListeners.delete(listener);
    };
  }

  // The set of push targets may have changed (a token registered, cleared,
  // dropped, or a device revoked). Lets the notifier start or end its timer
  // without polling the table.
  onPushTargetsChange(listener: () => void): () => void {
    this.pushListeners.add(listener);
    return () => {
      this.pushListeners.delete(listener);
    };
  }

  private emitPushTargetsChange(): void {
    for (const listener of this.pushListeners) {
      try {
        listener();
      } catch {
        // A listener must not break the write that triggered it.
      }
    }
  }

  list() {
    return this.db.select(deviceView).from(devices).all();
  }

  rename(id: string, input: PatchDeviceInput) {
    const name = this.validateName(input?.name);
    const row = this.db
      .update(devices)
      .set({ name })
      .where(eq(devices.id, id))
      .returning(deviceView)
      .get();
    if (!row) throw new NotFoundException(`Cihaz bulunamadı: ${id}`);
    return row;
  }

  revoke(id: string, now = new Date()) {
    const row = this.db
      .update(devices)
      // A revoked phone is never woken again: its push token goes with it.
      .set({ revoked_at: now, ...NO_PUSH_TOKEN })
      .where(eq(devices.id, id))
      .returning(deviceView)
      .get();
    if (!row) throw new NotFoundException(`Cihaz bulunamadı: ${id}`);
    this.emitPushTargetsChange();
    for (const listener of this.revokeListeners) {
      try {
        listener(id);
      } catch {
        // A listener must not break the write that triggered it.
      }
    }
    return row;
  }

  // PUSH-2: a phone registers where it can be woken. Only the device's own
  // row is ever written (the id comes from the authenticated identity, not
  // the request); no other row is read for or changed by the token, so the
  // same token may sit on several rows (see pushTargets for the dedupe).
  // The token is not echoed back.
  setOwnPushToken(deviceId: string, body: unknown, now = new Date()) {
    const input = this.validatePushTokenInput(body);
    this.writeOwnPushToken(deviceId, input, now);
    this.emitPushTargetsChange();
    return {
      push_enabled: true,
      provider: input.provider,
      environment: input.environment,
      updated_at: now,
    };
  }

  // Check-and-write in one IMMEDIATE transaction: the caller's row is
  // confirmed live (not revoked, push platform) under the write lock, and an
  // update that touches no row is a 404. A revoke that lands first wins.
  private writeOwnPushToken(
    deviceId: string,
    input: PushTokenInput,
    now: Date,
  ): void {
    this.db.transaction(
      (tx) => {
        const own = tx
          .select({
            platform: devices.platform,
            revoked_at: devices.revoked_at,
          })
          .from(devices)
          .where(eq(devices.id, deviceId))
          .get();
        if (!own || own.revoked_at) {
          throw new NotFoundException('Cihaz bulunamadı');
        }
        if (!(PUSH_PLATFORMS as readonly string[]).includes(own.platform)) {
          throw new ForbiddenException(PUSH_PLATFORM_MESSAGE);
        }
        const written = tx
          .update(devices)
          .set({
            push_token: input.token,
            push_provider: input.provider,
            push_environment: input.environment,
            push_updated_at: now,
          })
          .where(
            and(
              eq(devices.id, deviceId),
              isNull(devices.revoked_at),
              inArray(devices.platform, [...PUSH_PLATFORMS]),
            ),
          )
          .run();
        if (written.changes !== 1) {
          throw new NotFoundException('Cihaz bulunamadı');
        }
      },
      { behavior: 'immediate' },
    );
  }

  clearOwnPushToken(deviceId: string) {
    this.db
      .update(devices)
      .set(NO_PUSH_TOKEN)
      .where(eq(devices.id, deviceId))
      .run();
    this.emitPushTargetsChange();
    return { push_enabled: false };
  }

  // Devices a notification may go to right now: live iPhones with an APNs
  // token. A stray non-ios row (or a non-apns provider) is never a target,
  // whatever got stored. One target per (provider, environment, token): when
  // several live rows carry the same token (one phone paired twice), the
  // most recently registered row is used (ties: smallest id), so the phone
  // gets one notification. A revoked row is never a target; a live row with
  // the same token still is.
  pushTargets(): PushTargetRow[] {
    const rows = this.db
      .select({
        id: devices.id,
        platform: devices.platform,
        provider: devices.push_provider,
        environment: devices.push_environment,
        token: devices.push_token,
      })
      .from(devices)
      .where(
        and(
          isNull(devices.revoked_at),
          inArray(devices.platform, [...PUSH_PLATFORMS]),
          inArray(devices.push_provider, [...PUSH_PROVIDERS]),
          isNotNull(devices.push_token),
          isNotNull(devices.push_environment),
        ),
      )
      .orderBy(desc(devices.push_updated_at), asc(devices.id))
      .all() as PushTargetRow[];
    const seen = new Set<string>();
    return rows.filter((row) => {
      // Token is hex, provider/environment are fixed words: unambiguous.
      const key = `${row.provider} ${row.environment} ${row.token}`;
      if (seen.has(key)) return false;
      seen.add(key);
      return true;
    });
  }

  hasPushTargets(): boolean {
    return this.pushTargets().length > 0;
  }

  // Re-read just before sending: a device revoked (or re-registered) after
  // the target list was taken must not receive.
  isPushTargetCurrent(target: PushTargetRow): boolean {
    const row = this.db
      .select({
        platform: devices.platform,
        revoked_at: devices.revoked_at,
        provider: devices.push_provider,
        environment: devices.push_environment,
        token: devices.push_token,
      })
      .from(devices)
      .where(eq(devices.id, target.id))
      .get();
    return (
      !!row &&
      !row.revoked_at &&
      (PUSH_PLATFORMS as readonly string[]).includes(row.platform) &&
      row.provider !== null &&
      PUSH_PROVIDERS.has(row.provider) &&
      row.provider === target.provider &&
      row.environment === target.environment &&
      row.token === target.token
    );
  }

  // The provider said the token is dead (for that provider and
  // environment). It is cleared from every row that still holds exactly that
  // value there; a row re-registered with another token since is kept.
  dropPushToken(target: PushTargetRow): void {
    this.db
      .update(devices)
      .set(NO_PUSH_TOKEN)
      .where(
        and(
          eq(devices.push_token, target.token),
          eq(devices.push_provider, target.provider),
          eq(devices.push_environment, target.environment),
        ),
      )
      .run();
    this.emitPushTargetsChange();
  }

  createEnrollment(now = new Date()) {
    this.cleanupEnrollments(now);
    const code = this.uniqueEnrollmentCode();
    const expiresAt = new Date(now.getTime() + ENROLLMENT_TTL_MS);
    this.db
      .insert(deviceEnrollments)
      .values({ code, created_at: now, expires_at: expiresAt })
      .run();
    return { code, expires_at: expiresAt };
  }

  enroll(input: EnrollDeviceInput, now = new Date()) {
    const code =
      typeof input?.code === 'string' ? input.code.trim().toUpperCase() : '';
    const enrollment = code
      ? this.db
          .select()
          .from(deviceEnrollments)
          .where(
            and(
              eq(deviceEnrollments.code, code),
              isNull(deviceEnrollments.used_at),
              gt(deviceEnrollments.expires_at, now),
            ),
          )
          .get()
      : undefined;

    if (!enrollment) {
      this.recordUnknownCodeAttempt(now);
      throw new UnauthorizedException(INVALID_ENROLLMENT_MESSAGE);
    }

    let name: string;
    let platform: string;
    try {
      name = this.validateName(input.name);
      platform = this.validatePlatform(input.platform);
    } catch (error) {
      this.recordEnrollmentFailure(code, enrollment.failed_attempts, now);
      throw error;
    }

    const id = this.uniqueDeviceId();
    // 256 bits of random secret entropy makes online brute force meaningless,
    // so token auth intentionally has no rate limiter. Short enrollment codes
    // use the separate failure counter because their entropy is human-sized.
    const secret = randomBytes(TOKEN_SECRET_BYTES).toString('base64url');
    const token = `amd_${id}_${secret}`;
    this.db.transaction((tx) => {
      tx.update(deviceEnrollments)
        .set({ used_at: now })
        .where(
          and(
            eq(deviceEnrollments.code, code),
            isNull(deviceEnrollments.used_at),
          ),
        )
        .run();
      tx.insert(devices)
        .values({
          id,
          name,
          platform,
          // Only the digest is stored. The plaintext token leaves this method
          // once and cannot be reconstructed or displayed by GET /devices.
          token_hash: tokenHash(token),
          created_at: now,
        })
        .run();
    });
    return {
      device: { id, name, platform, created_at: now },
      token,
      token_notice:
        'Bu token yalnızca bir kez gösterilir; güvenli bir yerde saklayın.',
    };
  }

  authenticateDeviceToken(
    token: string,
    now = new Date(),
  ): RequestIdentity | undefined {
    const parsed = this.parseDeviceToken(token);
    if (!parsed) return undefined;

    // Deliberately no cache: every request reads revoked_at so losing a phone
    // can be handled by revoking it with effect on the very next request.
    const device = this.db
      .select()
      .from(devices)
      .where(eq(devices.id, parsed.id))
      .get();
    if (!device || device.revoked_at) return undefined;

    const givenHash = Buffer.from(tokenHash(token), 'hex');
    const storedHash = Buffer.from(device.token_hash, 'hex');
    if (
      givenHash.length !== storedHash.length ||
      !timingSafeEqual(givenHash, storedHash)
    ) {
      return undefined;
    }

    const staleBefore = new Date(now.getTime() - LAST_SEEN_INTERVAL_MS);
    this.db
      .update(devices)
      .set({ last_seen_at: now })
      .where(
        and(
          eq(devices.id, device.id),
          or(
            isNull(devices.last_seen_at),
            lte(devices.last_seen_at, staleBefore),
          ),
        ),
      )
      .run();
    return { kind: 'device', id: device.id, name: device.name };
  }

  // Gateway service devices use platform "other" and must not review work.
  authenticateReviewerDeviceToken(token: string): RequestIdentity | undefined {
    const identity = this.authenticateDeviceToken(token);
    if (!identity) return undefined;
    const device = this.db
      .select({ platform: devices.platform })
      .from(devices)
      .where(eq(devices.id, identity.id))
      .get();
    return device &&
      ['ios', 'android', 'desktop', 'cli'].includes(device.platform)
      ? identity
      : undefined;
  }

  // The platform a device enrolled with; undefined for an unknown id. Read on
  // the request, after the guard let this device in.
  platformOf(id: string): string | undefined {
    return this.db
      .select({ platform: devices.platform })
      .from(devices)
      .where(eq(devices.id, id))
      .get()?.platform;
  }

  cleanupEnrollments(now = new Date()): void {
    this.db
      .delete(deviceEnrollments)
      .where(
        or(
          lte(deviceEnrollments.expires_at, now),
          isNotNull(deviceEnrollments.used_at),
        ),
      )
      .run();
  }

  private parseDeviceToken(token: string): { id: string } | undefined {
    if (!token.startsWith('amd_')) return undefined;
    const separator = token.indexOf('_', 4);
    if (separator < 0) return undefined;
    const id = token.slice(4, separator);
    const secret = token.slice(separator + 1);
    if (!/^[a-f0-9]{16}$/.test(id) || !/^[A-Za-z0-9_-]{43}$/.test(secret)) {
      return undefined;
    }
    return { id };
  }

  private validatePushTokenInput(body: unknown): PushTokenInput {
    if (typeof body !== 'object' || body === null || Array.isArray(body)) {
      throw new BadRequestException('Gövde bir nesne olmalı');
    }
    const record = body as Record<string, unknown>;
    const unknownKeys = Object.keys(record).filter(
      (key) => !PUSH_BODY_KEYS.has(key),
    );
    if (unknownKeys.length > 0) {
      throw new BadRequestException('Bilinmeyen alan');
    }
    const { provider, environment, token } = record;
    if (typeof provider !== 'string' || !PUSH_PROVIDERS.has(provider)) {
      throw new BadRequestException('provider apns olmalı');
    }
    if (
      typeof environment !== 'string' ||
      !PUSH_ENVIRONMENTS.has(environment)
    ) {
      throw new BadRequestException(
        'environment sandbox ya da production olmalı',
      );
    }
    if (typeof token !== 'string' || token.length > 200) {
      throw new BadRequestException('token geçersiz');
    }
    const normalized = token.toLowerCase();
    if (!APNS_TOKEN.test(normalized)) {
      // The value is never echoed into the error.
      throw new BadRequestException('token geçersiz');
    }
    return {
      provider: 'apns',
      environment: environment as PushTokenInput['environment'],
      token: normalized,
    };
  }

  private validateName(value: unknown): string {
    if (typeof value !== 'string' || !value.trim()) {
      throw new BadRequestException('name gerekli');
    }
    const name = value.trim();
    if (name.length > 100) {
      throw new BadRequestException('name en fazla 100 karakter olabilir');
    }
    return name;
  }

  private validatePlatform(value: unknown): string {
    if (typeof value !== 'string' || !VALID_PLATFORMS.has(value)) {
      throw new BadRequestException(
        'platform ios, android, desktop, cli veya other olmalı',
      );
    }
    return value;
  }

  private uniqueDeviceId(): string {
    for (let attempt = 0; attempt < 10; attempt += 1) {
      const id = randomBytes(DEVICE_ID_BYTES).toString('hex');
      const exists = this.db
        .select({ id: devices.id })
        .from(devices)
        .where(eq(devices.id, id))
        .get();
      if (!exists) return id;
    }
    throw new Error('Benzersiz cihaz kimliği üretilemedi');
  }

  private uniqueEnrollmentCode(): string {
    for (let attempt = 0; attempt < 10; attempt += 1) {
      const code = enrollmentCode();
      const exists = this.db
        .select({ code: deviceEnrollments.code })
        .from(deviceEnrollments)
        .where(eq(deviceEnrollments.code, code))
        .get();
      if (!exists) return code;
    }
    throw new Error('Benzersiz eşleştirme kodu üretilemedi');
  }

  private recordUnknownCodeAttempt(now: Date): void {
    // The public request carries only the guessed code, not a separate
    // enrollment id. A miss therefore cannot be assigned to one row; charge
    // it to every live code and fail closed instead of leaving brute force
    // attempts uncounted.
    const active = this.db
      .select()
      .from(deviceEnrollments)
      .where(
        and(
          isNull(deviceEnrollments.used_at),
          gt(deviceEnrollments.expires_at, now),
        ),
      )
      .all();
    for (const enrollment of active) {
      this.recordEnrollmentFailure(
        enrollment.code,
        enrollment.failed_attempts,
        now,
      );
    }
  }

  private recordEnrollmentFailure(
    code: string,
    failedAttempts: number,
    now: Date,
  ): void {
    const next = failedAttempts + 1;
    this.db
      .update(deviceEnrollments)
      .set({
        failed_attempts: next,
        used_at: next >= MAX_ENROLLMENT_FAILURES ? now : null,
      })
      .where(
        and(
          eq(deviceEnrollments.code, code),
          isNull(deviceEnrollments.used_at),
        ),
      )
      .run();
  }
}
