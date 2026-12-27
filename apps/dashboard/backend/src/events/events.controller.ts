import {
  BadRequestException,
  Controller,
  Get,
  Query,
  Req,
  Res,
  ServiceUnavailableException,
} from '@nestjs/common';
import type { Request, Response } from 'express';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import {
  EventsService,
  MAX_PAGE_LIMIT,
  type ChangeEventView,
} from './events.service';

// Amadeus#27 6a-4. Two views of the same log: a stream for clients that can
// hold a connection, and a plain page for clients (or moments) that cannot.
// Auth is the global guard's, like every other route here.

// A comment line keeps the connection warm through Traefik and any
// intermediate proxy; 25 s is under the usual 30-60 s idle timeouts.
const PING_INTERVAL_MS = 25_000;
// Streams are cheap (one socket, one closure) but not free, and nothing
// else bounds how many a misbehaving client may open. The real fleet is a
// handful of gateways plus a desktop and a phone.
const MAX_STREAMS = 64;
// Per client (device, user session, or the local/legacy operator identity).
// A desktop needs one, a gateway one; a handful of windows is the realistic
// ceiling for a single identity.
const MAX_STREAMS_PER_OWNER = 8;
// How many backlog rows to read per query while catching a reconnecting
// client up. Bounded so one very stale client cannot materialize the whole
// retained log in memory at once.
const BACKLOG_CHUNK = 500;

const DEFAULT_PAGE_LIMIT = 500;

@Controller('events')
export class EventsController {
  private streams = 0;
  private readonly perOwner = new Map<string, number>();

  constructor(private readonly events: EventsService) {}

  // Polling/catch-up form. Also the fallback when a proxy eats SSE.
  @Get()
  page(@Query('cursor') cursorRaw?: string, @Query('limit') limitRaw?: string) {
    const cursor = parseCursor(cursorRaw);
    const limit = parseLimit(limitRaw);
    return this.events.since(cursor ?? 0, limit);
  }

  @Get('stream')
  async stream(
    @Req() req: Request,
    @Res() res: Response,
    @Query('cursor') cursorRaw?: string,
  ): Promise<void> {
    // EventSource sends the last id it saw on an automatic reconnect; an
    // explicit ?cursor= wins when both are present.
    const cursor =
      parseCursor(cursorRaw) ?? parseCursor(lastEventId(req)) ?? null;
    const owner = streamOwner(req);
    this.claimSlot(owner);

    // Registered before anything that can throw: from here on the slot,
    // the timer and the subscription are all released by exactly one path.
    let unsubscribe: (() => void) | null = null;
    let ping: NodeJS.Timeout | null = null;
    let closed = false;
    const close = () => {
      if (closed) return;
      closed = true;
      if (ping) clearInterval(ping);
      unsubscribe?.();
      this.releaseSlot(owner);
    };
    // 'close' fires for both a client disconnect and our own res.end();
    // 'error' for a socket that died mid-write.
    res.on('close', close);
    res.on('error', close);

    try {
      res.writeHead(200, {
        'Content-Type': 'text/event-stream; charset=utf-8',
        'Cache-Control': 'no-cache, no-transform',
        Connection: 'keep-alive',
        // Traefik does not buffer, but nginx in front of it would; this is
        // the conventional opt-out and is harmless elsewhere.
        'X-Accel-Buffering': 'no',
      });
      // Flush the headers so the client's "open" fires before the first
      // event, which may be minutes away on a quiet centre.
      res.flushHeaders?.();

      // Subscribe BEFORE reading the backlog: a change recorded while we are
      // draining must be buffered, not lost. The buffer is what makes the
      // awaits in the drain loop below safe.
      let sent = cursor ?? this.events.head();
      let live: ChangeEventView[] | null = [];
      unsubscribe = this.events.subscribe((event) => {
        // Only the handover from backlog to live needs de-duplication (an
        // event can be in both). Afterwards everything is forwarded as it
        // arrives - filtering on "id must grow" here would silently drop an
        // event whose id was reused after a rolled-back transaction.
        if (live) {
          live.push(event);
          return;
        }
        void write(res, formatEvent(event)).catch(() => undefined);
      });

      ping = setInterval(
        () => void write(res, ': ping\n\n').catch(() => undefined),
        PING_INTERVAL_MS,
      );
      // A Node timer keeps the process alive; a stream must not.
      ping.unref?.();

      if (cursor !== null && this.events.hasGap(cursor)) {
        // The client's cursor is outside what is retained (too old, or from
        // another database); replaying what is left would silently skip the
        // difference. Tell it to refetch.
        sent = this.events.head();
        await write(
          res,
          `event: reset\ndata: ${JSON.stringify({ cursor: sent })}\n\n`,
        );
      } else if (cursor !== null) {
        for (;;) {
          const page = this.events.since(sent, BACKLOG_CHUNK);
          for (const event of page.events) await write(res, formatEvent(event));
          sent = page.cursor;
          if (page.events.length < BACKLOG_CHUNK) break;
          if (closed) return;
          // Yield between chunks: catching up a client that was away for
          // days must not stall every other request in this process.
          await new Promise((resolve) => setImmediate(resolve));
        }
      }

      // A client with no cursor starts from "now": it has just done (or is
      // about to do) a full fetch, and replaying a week of history would
      // tell it nothing it does not already know.
      await write(
        res,
        `event: ready\ndata: ${JSON.stringify({ cursor: sent })}\n\n`,
      );

      // Hand over to live delivery; anything recorded while we were draining
      // and not already covered goes out now, in id order.
      const buffered = live;
      live = null;
      for (const event of buffered) {
        if (event.id <= sent) continue;
        await write(res, formatEvent(event));
      }
    } catch (error) {
      close();
      throw error;
    }
  }

  // A stream slot is taken per connection and, on top of the global ceiling,
  // per client: one desktop reconnecting in a loop must not be able to lock
  // every gateway out of the stream (and into 30 s polling).
  private claimSlot(owner: string): void {
    if (this.streams >= MAX_STREAMS) {
      throw new ServiceUnavailableException(
        `too many open event streams (max ${MAX_STREAMS})`,
      );
    }
    const mine = this.perOwner.get(owner) ?? 0;
    if (mine >= MAX_STREAMS_PER_OWNER) {
      throw new ServiceUnavailableException(
        `too many open event streams for this client (max ${MAX_STREAMS_PER_OWNER})`,
      );
    }
    this.streams += 1;
    this.perOwner.set(owner, mine + 1);
  }

  private releaseSlot(owner: string): void {
    this.streams -= 1;
    const mine = (this.perOwner.get(owner) ?? 1) - 1;
    // Deleted at zero: the map must not grow one entry per device forever.
    if (mine <= 0) this.perOwner.delete(owner);
    else this.perOwner.set(owner, mine);
  }
}

// Who is holding this stream. Falls back to the socket's address when the
// guard is disabled (the local, auth-free instance), which is still a
// better bucket than one global counter.
function streamOwner(req: Request): string {
  const identity = (req as AuthenticatedRequest).amadeusIdentity;
  if (identity) return `${identity.kind}:${identity.id}`;
  return req.ip ?? 'unknown';
}

function formatEvent(event: ChangeEventView): string {
  // id: is what EventSource echoes back as Last-Event-ID after a drop.
  return `id: ${event.id}\nevent: change\ndata: ${JSON.stringify({
    id: event.id,
    collection: event.collection,
    entity_id: event.entity_id,
    kind: event.kind,
    created_at: event.created_at.toISOString(),
  })}\n\n`;
}

// Writes one frame, waiting for the socket to drain when the kernel buffer
// is full. Without that wait a slow reader would have its whole backlog
// buffered in this process's memory.
async function write(res: Response, chunk: string): Promise<void> {
  if (res.writableEnded || res.destroyed) return;
  if (res.write(chunk)) return;
  await new Promise<void>((resolve) => {
    const done = () => {
      res.off('drain', done);
      res.off('close', done);
      resolve();
    };
    res.once('drain', done);
    res.once('close', done);
  });
}

function lastEventId(req: Request): string | undefined {
  const header = req.headers['last-event-id'];
  return Array.isArray(header) ? header[0] : header;
}

// Returns null for "not given"; 0 is a meaningful cursor (replay everything
// retained), so it cannot double as the absent value.
function parseCursor(raw: string | undefined): number | null {
  if (raw === undefined || raw === '') return null;
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value < 0) {
    throw new BadRequestException('cursor must be an integer >= 0');
  }
  return value;
}

function parseLimit(raw: string | undefined): number {
  if (raw === undefined || raw === '') return DEFAULT_PAGE_LIMIT;
  const value = Number(raw);
  if (!Number.isSafeInteger(value) || value < 1) {
    throw new BadRequestException('limit must be an integer >= 1');
  }
  if (value > MAX_PAGE_LIMIT) {
    throw new BadRequestException(`limit must be at most ${MAX_PAGE_LIMIT}`);
  }
  return value;
}
