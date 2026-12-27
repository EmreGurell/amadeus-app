import { Inject, Injectable, Logger, Optional } from '@nestjs/common';
import type { RequestHandler } from 'express';
import { AsyncLocalStorage } from 'node:async_hooks';
import { isIP } from 'node:net';
import { desc, lt, lte } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { authEvents, type AuthEventRow } from '../db/schema';
import { isLoopbackPeer } from './loopback-peer';

export const AUTH_EVENT_KINDS = [
  'login.succeeded',
  'login.failed',
  'login.locked',
  'login.blocked',
  'account.created',
  'account.renamed',
  'password.changed',
  'password.reset',
  'session.refresh_replayed',
  'session.logout',
  'provider.linked',
  'provider.unlinked',
] as const;
export type AuthEventKind = (typeof AUTH_EVENT_KINDS)[number];

export interface AuthEventInput {
  userId?: string | null;
  sessionId?: string | null;
  // Small, non-secret facts: {"method":"github"}.
  detail?: Record<string, string>;
}

export interface AuthEventView {
  id: number;
  at: string;
  kind: string;
  user_id: string | null;
  session_id: string | null;
  source: string;
  user_agent: string | null;
  detail: Record<string, string> | null;
}

// The newest rows are kept; older ones are dropped as new ones arrive.
export const MAX_AUTH_EVENTS = 5000;
const MAX_USER_AGENT = 120;
const MAX_DETAIL_VALUE = 64;

// Where the request that is being handled came from, for the log. Set once per
// request by auditContextMiddleware; events outside a request (a CLI) get
// "local".
interface Origin {
  source: string;
  userAgent: string | null;
}
const origin = new AsyncLocalStorage<Origin>();

// The peer address with its host part masked (IPv4 /24, IPv6 /48): enough to
// tell "home" from "somewhere else", not enough to identify a connection.
export function maskPeer(address: string | undefined): string {
  if (!address) return 'unknown';
  if (isLoopbackPeer(address)) return 'loopback';
  const plain = address.toLowerCase().startsWith('::ffff:')
    ? address.slice('::ffff:'.length)
    : address;
  if (isIP(plain) === 4)
    return `${plain.split('.').slice(0, 3).join('.')}.0/24`;
  if (isIP(plain) === 6) {
    const groups = expandV6(plain);
    return groups ? `${groups.slice(0, 3).join(':')}::/48` : 'unknown';
  }
  return 'unknown';
}

function expandV6(address: string): string[] | null {
  const [head, tail] = address.split('::');
  const left = head ? head.split(':') : [];
  const right = tail === undefined ? [] : tail ? tail.split(':') : [];
  const missing = 8 - left.length - right.length;
  if (tail === undefined ? left.length !== 8 : missing < 0) return null;
  return [
    ...left,
    ...Array<string>(tail === undefined ? 0 : missing).fill('0'),
    ...right,
  ].map((group) => group.toLowerCase().replace(/^0+(?=.)/, ''));
}

// Binds the request's origin for everything that runs under it. Register it
// after Host validation and before the routes.
export function auditContextMiddleware(): RequestHandler {
  return (req, _res, next) => {
    const agent = req.headers['user-agent'];
    origin.run(
      {
        source: maskPeer(req.socket.remoteAddress),
        userAgent:
          typeof agent === 'string' && agent
            ? agent.slice(0, MAX_USER_AGENT)
            : null,
      },
      next,
    );
  };
}

@Injectable()
export class AuditService {
  private readonly logger = new Logger(AuditService.name);

  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  // Never throws: a failing log must not turn a sign-in into an error.
  record(
    kind: AuthEventKind,
    input: AuthEventInput = {},
    now = new Date(),
  ): void {
    try {
      const where = origin.getStore();
      const row = this.db
        .insert(authEvents)
        .values({
          at: now,
          kind,
          user_id: input.userId ?? null,
          session_id: input.sessionId ?? null,
          source: where?.source ?? 'local',
          user_agent: where?.userAgent ?? null,
          detail: input.detail ? JSON.stringify(clean(input.detail)) : null,
        })
        .returning({ id: authEvents.id })
        .get();
      // Ids only grow, so "older than the newest MAX rows" is a plain id
      // comparison, cheap on every insert and independent of restarts.
      if (row && row.id > MAX_AUTH_EVENTS) {
        this.db
          .delete(authEvents)
          .where(lte(authEvents.id, row.id - MAX_AUTH_EVENTS))
          .run();
      }
    } catch (error) {
      this.logger.warn(`auth event ${kind} could not be recorded`);
      void error;
    }
  }

  // Newest first. `before` is the id of the last row of the previous page.
  list(
    limit = 50,
    before?: number,
  ): { events: AuthEventView[]; next_before: number | null } {
    const size = Math.min(Math.max(Math.trunc(limit) || 50, 1), 200);
    const query = this.db.select().from(authEvents);
    const rows = (
      before === undefined ? query : query.where(lt(authEvents.id, before))
    )
      .orderBy(desc(authEvents.id))
      .limit(size + 1)
      .all();
    const page = rows.slice(0, size);
    return {
      events: page.map(view),
      next_before: rows.length > size ? page[page.length - 1].id : null,
    };
  }
}

function clean(detail: Record<string, string>): Record<string, string> {
  return Object.fromEntries(
    Object.entries(detail).map(([key, value]) => [
      key.slice(0, MAX_DETAIL_VALUE),
      String(value).slice(0, MAX_DETAIL_VALUE),
    ]),
  );
}

function view(row: AuthEventRow): AuthEventView {
  let detail: Record<string, string> | null = null;
  if (row.detail) {
    try {
      detail = JSON.parse(row.detail) as Record<string, string>;
    } catch {
      detail = null;
    }
  }
  return {
    id: row.id,
    at: row.at.toISOString(),
    kind: row.kind,
    user_id: row.user_id,
    session_id: row.session_id,
    source: row.source,
    user_agent: row.user_agent,
    detail,
  };
}
