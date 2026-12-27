import { Inject, Injectable, Logger } from '@nestjs/common';
import { asc, gt, lt, sql } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { changeEvents, type ChangeEventRow } from '../db/schema';

// Amadeus#27 6a-4. The centre's change log: every write to a collection a
// client mirrors records one row here, and clients follow that log instead
// of polling each collection on a timer. The log carries identity only -
// see schema.ts's note on changeEvents for why no payload.
//
// Live delivery is in-process (a Set of listeners, not a pub/sub bus): the
// centre is a single Nest process on the VPS. A second replica would need
// a shared bus, but it would also need a shared DB first - the whole 6a
// design (spec 06a) is one backend owning one SQLite file.

export const CHANGE_COLLECTIONS = [
  'agents',
  'skills',
  'accounts',
  'agent_skills',
  'environments',
  'tasks',
  'rules',
  'chat_projects',
  'project_sources',
  'chat_sessions',
  'voice_settings',
] as const;

export type ChangeCollection = (typeof CHANGE_COLLECTIONS)[number];
// 'delivered' is sent next to 'updated' when an automation's result lands in a
// chat. A client that does not know it drops it (the desktop parser does), and
// the 'updated' beside it still refreshes that client.
export type ChangeKind = 'created' | 'updated' | 'deleted' | 'delivered';

// Wire shape: snake_case, like every other row in this API.
export interface ChangeEventView {
  id: number;
  collection: ChangeCollection;
  entity_id: string;
  kind: ChangeKind;
  created_at: Date;
}

export interface ChangePage {
  // The cursor to send next time: the last event's id, or the unchanged
  // input cursor when nothing happened. A client that stores this survives
  // a restart without refetching.
  cursor: number;
  // True when the requested cursor is older than the oldest retained event:
  // some changes were pruned before this client came back, so following the
  // log alone would leave it stale. The client must do a full refetch once
  // and continue from `cursor`.
  reset: boolean;
  events: ChangeEventView[];
}

// Retention: a client that has been away longer than this gets a reset
// instead of a replay. Both bounds are generous for a log whose rows are
// ~60 bytes - the point is that the table never grows without limit on a
// box that runs for months.
export const RETENTION_MS = 7 * 24 * 60 * 60 * 1000;
export const MAX_ROWS = 10_000;
// Pruning scans by created_at/id, so it is cheap, but pointless on every
// single write; once per this many recorded events is enough to keep the
// table within a few percent of MAX_ROWS.
const PRUNE_EVERY = 100;

const DEFAULT_PAGE_LIMIT = 500;
export const MAX_PAGE_LIMIT = 2_000;

export type ChangeListener = (event: ChangeEventView) => void;

function toView(row: ChangeEventRow): ChangeEventView {
  return {
    id: row.id,
    collection: row.collection as ChangeCollection,
    entity_id: row.entity_id,
    kind: row.kind as ChangeKind,
    created_at: row.created_at,
  };
}

@Injectable()
export class EventsService {
  private readonly logger = new Logger(EventsService.name);
  private readonly listeners = new Set<ChangeListener>();
  private recordsSincePrune = 0;

  constructor(@Inject(DB) private readonly db: DrizzleDb) {}

  // record is called from inside write paths that have already committed
  // their real change. It must never turn a successful write into a failed
  // request, so a broken log is logged and swallowed here rather than
  // thrown - the fingerprint poll (GET /sync/state) and the clients' own
  // fallback refetch still converge, just slower.
  record(
    collection: ChangeCollection,
    entityId: string,
    kind: ChangeKind,
    now = new Date(),
  ): void {
    let view: ChangeEventView;
    try {
      const row = this.db
        .insert(changeEvents)
        .values({
          collection,
          entity_id: entityId,
          kind,
          created_at: now,
        })
        .returning()
        .get();
      view = toView(row);
    } catch (error) {
      this.logger.error(
        `değişiklik olayı yazılamadı (${collection}/${entityId}/${kind})`,
        error instanceof Error ? error.stack : String(error),
      );
      return;
    }

    if (++this.recordsSincePrune >= PRUNE_EVERY) {
      this.recordsSincePrune = 0;
      this.prune(now);
    }

    for (const listener of this.listeners) {
      try {
        listener(view);
      } catch (error) {
        // One stuck stream must not stop the others from being notified.
        this.logger.warn(
          `olay dinleyicisi hata verdi: ${error instanceof Error ? error.message : String(error)}`,
        );
      }
    }
  }

  // since returns everything after cursor, oldest first. cursor 0 means
  // "from the beginning of what is retained", which for a first-time client
  // is normally not what it wants - it should read head() and do a full
  // fetch instead.
  since(cursor: number, limit = DEFAULT_PAGE_LIMIT): ChangePage {
    const rows = this.db
      .select()
      .from(changeEvents)
      .where(gt(changeEvents.id, cursor))
      .orderBy(asc(changeEvents.id))
      .limit(Math.min(limit, MAX_PAGE_LIMIT))
      .all();
    const events = rows.map(toView);
    return {
      cursor: events.length > 0 ? events[events.length - 1].id : cursor,
      reset: this.hasGap(cursor),
      events,
    };
  }

  // head is the newest id, i.e. the cursor a client that just did a full
  // fetch should continue from.
  head(): number {
    const row = this.db
      .select({ value: sql<number | null>`max(${changeEvents.id})` })
      .from(changeEvents)
      .get();
    return row?.value ?? 0;
  }

  // A gap means the client's cursor does not sit inside what is retained, so
  // following the log from it would silently skip something. That is either
  // a cursor older than the oldest retained event (the pruned prefix - and
  // cursor 0 on a non-empty log is exactly that case), or one ahead of the
  // newest, which means the cursor came from a different database: a restore
  // from backup, or a replaced dashboard.db. Both need a full refetch.
  hasGap(cursor: number): boolean {
    const row = this.db
      .select({
        oldest: sql<number | null>`min(${changeEvents.id})`,
        newest: sql<number | null>`max(${changeEvents.id})`,
      })
      .from(changeEvents)
      .get();
    const oldest = row?.oldest;
    if (oldest == null) return cursor > 0;
    return cursor < oldest - 1 || cursor > (row?.newest ?? oldest);
  }

  subscribe(listener: ChangeListener): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  listenerCount(): number {
    return this.listeners.size;
  }

  // prune drops events older than RETENTION_MS, then trims the head of the
  // log down to MAX_ROWS. Both deletes are by id range so they never touch
  // the rows a live stream is about to send.
  prune(now = new Date()): number {
    const cutoff = new Date(now.getTime() - RETENTION_MS);
    let deleted = this.db
      .delete(changeEvents)
      .where(lt(changeEvents.created_at, cutoff))
      .run().changes;

    const total =
      this.db
        .select({ value: sql<number>`count(*)` })
        .from(changeEvents)
        .get()?.value ?? 0;
    if (total > MAX_ROWS) {
      // The id of the oldest row we intend to keep; everything below it goes.
      const firstKept = this.db
        .select({ id: changeEvents.id })
        .from(changeEvents)
        .orderBy(asc(changeEvents.id))
        .limit(1)
        .offset(total - MAX_ROWS)
        .get();
      if (firstKept) {
        deleted += this.db
          .delete(changeEvents)
          .where(lt(changeEvents.id, firstKept.id))
          .run().changes;
      }
    }
    return deleted;
  }
}
