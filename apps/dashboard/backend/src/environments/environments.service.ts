import {
  BadRequestException,
  ForbiddenException,
  Inject,
  Injectable,
  NotFoundException,
} from '@nestjs/common';
import { eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { environments, type EnvironmentRow } from '../db/schema';
import type { RequestIdentity } from '../devices/auth-identity';
import { EventsService } from '../events/events.service';

// Amadeus#27 6a-1. An environment is a gateway that runs turns; the centre
// only records that it exists, who registered it, when it last spoke and
// what it says it can do. Nothing here dispatches work yet - that is 6a-5.

// A heartbeat older than this and the environment is reported offline. The
// gateway beats every HEARTBEAT_INTERVAL_MS; three missed beats is "gone",
// which keeps a laptop lid-close visible within a minute and a half without
// flapping on one slow request.
export const HEARTBEAT_INTERVAL_MS = 30_000;
export const ONLINE_WINDOW_MS = 3 * HEARTBEAT_INTERVAL_MS;

const ENVIRONMENT_ID = /^[a-z0-9][a-z0-9-]{0,63}$/;
const VALID_KINDS = new Set(['vps', 'pc']);
const MAX_NAME_LENGTH = 120;
const MAX_VERSION_LENGTH = 64;
const MAX_CAPABILITIES_BYTES = 16 * 1024;

export interface RegisterEnvironmentInput {
  name: string;
  kind: string;
  gateway_version?: string | null;
  capabilities: Record<string, unknown>;
}

export interface HeartbeatInput {
  capabilities?: Record<string, unknown>;
}

// Wire shape: snake_case like every other row in this API. online is
// derived from last_heartbeat_at at read time, never stored - a stored flag
// would go stale the moment the gateway died.
export interface EnvironmentView {
  id: string;
  name: string;
  kind: string;
  device_id: string | null;
  gateway_version: string | null;
  capabilities: Record<string, unknown>;
  registered_at: Date;
  last_heartbeat_at: Date;
  online: boolean;
}

function validateCapabilities(
  value: unknown,
  required: boolean,
): Record<string, unknown> | undefined {
  // undefined and null both mean "keep what is stored" on a heartbeat.
  if (value === undefined || value === null) {
    if (required) throw new BadRequestException('capabilities is required');
    return undefined;
  }
  if (typeof value !== 'object' || Array.isArray(value)) {
    throw new BadRequestException('capabilities must be a JSON object');
  }
  const encoded = JSON.stringify(value);
  if (Buffer.byteLength(encoded) > MAX_CAPABILITIES_BYTES) {
    throw new BadRequestException(
      `capabilities exceeds ${MAX_CAPABILITIES_BYTES} bytes`,
    );
  }
  return value as Record<string, unknown>;
}

@Injectable()
export class EnvironmentsService {
  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly events: EventsService,
  ) {}

  // Upsert. Ownership rules live in assertOwner; the first registration by
  // a device binds the record to that device.
  register(
    id: string,
    input: RegisterEnvironmentInput,
    identity: RequestIdentity,
    now = new Date(),
  ): EnvironmentView {
    if (!ENVIRONMENT_ID.test(id)) {
      throw new BadRequestException(
        'environment id must be 1-64 chars of [a-z0-9-], starting with [a-z0-9]',
      );
    }
    const name = input.name?.trim();
    if (!name || name.length > MAX_NAME_LENGTH) {
      throw new BadRequestException(
        `name is required (max ${MAX_NAME_LENGTH} chars)`,
      );
    }
    if (!VALID_KINDS.has(input.kind)) {
      throw new BadRequestException('kind must be one of: vps, pc');
    }
    const capabilities = validateCapabilities(input.capabilities, true)!;
    const gatewayVersion = input.gateway_version?.trim() || null;
    if (gatewayVersion && gatewayVersion.length > MAX_VERSION_LENGTH) {
      throw new BadRequestException(
        `gateway_version exceeds ${MAX_VERSION_LENGTH} chars`,
      );
    }
    const deviceId = identity.kind === 'device' ? identity.id : null;

    const existing = this.getRow(id);
    if (existing) {
      this.assertOwner(existing, identity);
      this.db
        .update(environments)
        .set({
          name,
          kind: input.kind,
          // A legacy/local re-registration keeps the original device binding;
          // only a device identity can (re)bind, and only to itself.
          device_id: deviceId ?? existing.device_id,
          gateway_version: gatewayVersion,
          capabilities: JSON.stringify(capabilities),
          last_heartbeat_at: now,
        })
        .where(eq(environments.id, id))
        .run();
      this.events.record('environments', id, 'updated', now);
    } else {
      this.db
        .insert(environments)
        .values({
          id,
          name,
          kind: input.kind,
          device_id: deviceId,
          gateway_version: gatewayVersion,
          capabilities: JSON.stringify(capabilities),
          registered_at: now,
          last_heartbeat_at: now,
        })
        .run();
      this.events.record('environments', id, 'created', now);
    }
    return this.view(this.getRow(id)!, now);
  }

  heartbeat(
    id: string,
    input: HeartbeatInput,
    identity: RequestIdentity,
    now = new Date(),
  ): EnvironmentView {
    const row = this.getRow(id);
    if (!row) throw new NotFoundException(`environment ${id} not found`);
    this.assertOwner(row, identity);
    const capabilities = validateCapabilities(input?.capabilities, false);
    const encoded =
      capabilities === undefined ? undefined : JSON.stringify(capabilities);
    const wasOnline =
      now.getTime() - row.last_heartbeat_at.getTime() <= ONLINE_WINDOW_MS;
    this.db
      .update(environments)
      .set({
        last_heartbeat_at: now,
        ...(encoded !== undefined ? { capabilities: encoded } : {}),
      })
      .where(eq(environments.id, id))
      .run();
    // A beat every HEARTBEAT_INTERVAL_MS from every environment must not
    // become an event every HEARTBEAT_INTERVAL_MS for every client - the log
    // would be nothing but heartbeats. Only what a reader cannot derive on
    // its own is recorded: changed capabilities, and the moment an
    // environment comes back (online is computed from last_heartbeat_at, so
    // going offline needs no event - every client's own clock gets there).
    if (!wasOnline || (encoded !== undefined && encoded !== row.capabilities)) {
      this.events.record('environments', id, 'updated', now);
    }
    return this.view(this.getRow(id)!, now);
  }

  list(now = new Date()): EnvironmentView[] {
    return this.db
      .select()
      .from(environments)
      .orderBy(environments.registered_at)
      .all()
      .map((row) => this.view(row, now));
  }

  get(id: string, now = new Date()): EnvironmentView {
    const row = this.getRow(id);
    if (!row) throw new NotFoundException(`environment ${id} not found`);
    return this.view(row, now);
  }

  remove(id: string, identity: RequestIdentity): void {
    const row = this.getRow(id);
    if (!row) throw new NotFoundException(`environment ${id} not found`);
    this.assertOwner(row, identity);
    this.db.delete(environments).where(eq(environments.id, id)).run();
    this.events.record('environments', id, 'deleted');
  }

  // A device owns exactly the record bound to its own id. Everything else -
  // another device's record, or an operator-registered one with no device
  // binding (device_id null: the default deployment path, since the gateway
  // falls back to the shared AMADEUS_TASKS_TOKEN) - is refused for a device
  // identity: no silent adoption, no heartbeat, no delete, so a stolen phone
  // token cannot poison or remove another machine's environment (Sonnet
  // review, 6a-1). Operator identities (legacy/local) pass, and a legacy
  // re-registration keeps an existing device binding rather than clearing it.
  private assertOwner(row: EnvironmentRow, identity: RequestIdentity): void {
    if (identity.kind !== 'device') return;
    if (row.device_id !== identity.id) {
      throw new ForbiddenException(
        row.device_id === null
          ? 'environment is operator-registered; devices cannot modify it'
          : 'environment is registered to another device',
      );
    }
  }

  // Amadeus#27 6d-2: distinct from assertOwner (which governs who may
  // MODIFY an environment's own record, and deliberately lets a person's
  // own session/reviewer phone through so they can manage it from the
  // dashboard) - this governs who may act AS this environment to retrieve
  // a project's GitHub clone credential (full repo:read/write scope via
  // the vault OAuth token, see ProjectsService.cloneCredential). Only a
  // genuine machine identity may: the device actually paired to this
  // environment id, the legacy/operator machine secret, or a trusted
  // internal 'local' identity (never issued by the HTTP auth guard). A person's own login session or a paired reviewer phone must
  // never receive this raw credential, even though both may legitimately
  // manage the record through authenticated requests.
  assertMayActAsEnvironment(id: string, identity: RequestIdentity): void {
    const row = this.getRow(id);
    if (!row) throw new NotFoundException(`environment ${id} not found`);
    if (identity.kind === 'device') {
      if (row.device_id === identity.id) return;
      throw new ForbiddenException(
        row.device_id === null
          ? 'environment is operator-registered; devices cannot act as it'
          : 'environment is registered to another device',
      );
    }
    if (identity.kind === 'legacy' || identity.kind === 'local') return;
    throw new ForbiddenException(
      'only a registered environment (its own device, or the legacy machine secret) may act as it',
    );
  }

  private getRow(id: string): EnvironmentRow | undefined {
    return this.db
      .select()
      .from(environments)
      .where(eq(environments.id, id))
      .get();
  }

  private view(row: EnvironmentRow, now: Date): EnvironmentView {
    let capabilities: Record<string, unknown> = {};
    try {
      const parsed: unknown = JSON.parse(row.capabilities);
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        capabilities = parsed as Record<string, unknown>;
      }
    } catch {
      // A row this service wrote is always valid JSON; anything else is a
      // hand-edited DB and reads as "no capabilities" rather than a 500.
    }
    return {
      id: row.id,
      name: row.name,
      kind: row.kind,
      device_id: row.device_id,
      gateway_version: row.gateway_version,
      capabilities,
      registered_at: row.registered_at,
      last_heartbeat_at: row.last_heartbeat_at,
      online:
        now.getTime() - row.last_heartbeat_at.getTime() <= ONLINE_WINDOW_MS,
    };
  }
}
