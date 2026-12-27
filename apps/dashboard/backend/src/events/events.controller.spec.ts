import {
  BadRequestException,
  ServiceUnavailableException,
} from '@nestjs/common';
import type { Request, Response } from 'express';
import { createDb, type DrizzleDb } from '../db/client';
import { EventsController } from './events.controller';
import { EventsService, RETENTION_MS } from './events.service';

// A response stub with just the surface the controller touches. Enough to
// assert the exact bytes on the wire, which is what an SSE contract is.
class FakeResponse {
  chunks: string[] = [];
  status = 0;
  headers: Record<string, string> = {};
  writableEnded = false;
  private closeHandlers: (() => void)[] = [];

  writeHead(status: number, headers: Record<string, string>) {
    this.status = status;
    this.headers = headers;
    return this;
  }
  flushHeaders() {}
  write(chunk: string) {
    this.chunks.push(chunk);
    return true;
  }
  on(event: string, handler: () => void) {
    if (event === 'close') this.closeHandlers.push(handler);
    return this;
  }
  disconnect() {
    this.writableEnded = true;
    for (const handler of this.closeHandlers) handler();
  }
  get body(): string {
    return this.chunks.join('');
  }
  get sse(): Response {
    return this as unknown as Response;
  }
}

function request(headers: Record<string, string> = {}): Request {
  return { headers } as unknown as Request;
}

// A request carrying a paired device's identity, the way the global guard
// leaves it - the stream budget is per client.
function device(id: string): Request {
  return {
    headers: {},
    amadeusIdentity: { kind: 'device', id, name: id },
  } as unknown as Request;
}

function dataLines(body: string): string[] {
  return body
    .split('\n')
    .filter((line) => line.startsWith('data: '))
    .map((line) => line.slice('data: '.length));
}

describe('EventsController', () => {
  let db: DrizzleDb;
  let events: EventsService;
  let controller: EventsController;
  const t0 = new Date('2026-09-17T10:00:00.000Z');

  beforeEach(() => {
    db = createDb(':memory:');
    events = new EventsService(db);
    controller = new EventsController(events);
  });

  it('a cursorless stream starts at the head and then streams live changes', async () => {
    events.record('agents', 'hera', 'created', t0);
    const res = new FakeResponse();
    await controller.stream(request(), res.sse);

    expect(res.status).toBe(200);
    expect(res.headers['Content-Type']).toBe(
      'text/event-stream; charset=utf-8',
    );
    expect(res.headers['X-Accel-Buffering']).toBe('no');
    // The pre-existing event is NOT replayed - the client's full fetch
    // already covers it - but its id is handed over as the cursor.
    expect(res.body).toBe(
      `event: ready\ndata: {"cursor":${events.head()}}\n\n`,
    );

    events.record('skills', 'browse', 'updated', t0);
    expect(res.body).toContain('event: change');
    expect(res.body).toContain(`id: ${events.head()}\n`);
    expect(JSON.parse(dataLines(res.body)[1])).toMatchObject({
      collection: 'skills',
      entity_id: 'browse',
      kind: 'updated',
    });
  });

  it('a stream with a cursor replays the backlog before going live', async () => {
    events.record('agents', 'a', 'created', t0);
    const cursor = events.head();
    events.record('agents', 'b', 'created', t0);
    events.record('agents', 'c', 'created', t0);

    const res = new FakeResponse();
    await controller.stream(request(), res.sse, String(cursor));

    const payloads = dataLines(res.body).map(
      (line) => JSON.parse(line) as { entity_id?: string; cursor?: number },
    );
    expect(payloads.map((p) => p.entity_id)).toEqual(['b', 'c', undefined]);
    expect(payloads[2].cursor).toBe(events.head());

    events.record('agents', 'd', 'created', t0);
    expect(dataLines(res.body)).toHaveLength(4);
    expect(res.body.endsWith('\n\n')).toBe(true);
  });

  it('Last-Event-ID resumes the same way an explicit cursor does', async () => {
    events.record('agents', 'a', 'created', t0);
    const cursor = events.head();
    events.record('agents', 'b', 'created', t0);

    const res = new FakeResponse();
    await controller.stream(
      request({ 'last-event-id': String(cursor) }),
      res.sse,
    );
    expect(
      dataLines(res.body).map(
        (line) => (JSON.parse(line) as { entity_id?: string }).entity_id,
      ),
    ).toEqual(['b', undefined]);
  });

  it('a cursor older than retention gets a reset instead of a partial replay', async () => {
    events.record('agents', 'a', 'created', t0);
    const stale = events.head();
    // 'b' happens while the client is away and is pruned before it returns:
    // replaying from `stale` would skip it silently.
    events.record('agents', 'b', 'created', t0);
    events.prune(new Date(t0.getTime() + RETENTION_MS + 1000));
    events.record('agents', 'c', 'created', t0);

    const res = new FakeResponse();
    await controller.stream(request(), res.sse, String(stale));

    expect(res.body).toContain('event: reset');
    expect(res.body).not.toContain('event: change');
    // The reset carries the cursor to continue from, so the client refetches
    // once and never replays the pruned window.
    expect(JSON.parse(dataLines(res.body)[0])).toEqual({
      cursor: events.head(),
    });
  });

  it('pings on an idle stream and stops everything when the client leaves', async () => {
    jest.useFakeTimers();
    try {
      const res = new FakeResponse();
      await controller.stream(request(), res.sse);
      jest.advanceTimersByTime(60_000);
      expect(res.body.match(/: ping\n\n/g)).toHaveLength(2);

      res.disconnect();
      expect(events.listenerCount()).toBe(0);
      jest.advanceTimersByTime(60_000);
      events.record('agents', 'a', 'created', t0);
      expect(res.body.match(/: ping\n\n/g)).toHaveLength(2);
    } finally {
      jest.useRealTimers();
    }
  });

  it('refuses a stream past the global limit and frees the slot on close', async () => {
    const open: FakeResponse[] = [];
    // Spread over many identities: one client on its own is capped lower.
    for (let i = 0; i < 64; i += 1) {
      const res = new FakeResponse();
      await controller.stream(device(`dev-${i}`), res.sse);
      open.push(res);
    }
    await expect(
      controller.stream(device('dev-last'), new FakeResponse().sse),
    ).rejects.toThrow(ServiceUnavailableException);
    open[0].disconnect();
    await expect(
      controller.stream(device('dev-last'), new FakeResponse().sse),
    ).resolves.toBeUndefined();
  });

  it('caps one client on its own, so it cannot starve the other devices', async () => {
    const mine: FakeResponse[] = [];
    for (let i = 0; i < 8; i += 1) {
      const res = new FakeResponse();
      await controller.stream(device('dev-noisy'), res.sse);
      mine.push(res);
    }
    await expect(
      controller.stream(device('dev-noisy'), new FakeResponse().sse),
    ).rejects.toThrow(ServiceUnavailableException);
    // Another device is unaffected, and the noisy one gets its slot back.
    await expect(
      controller.stream(device('dev-quiet'), new FakeResponse().sse),
    ).resolves.toBeUndefined();
    mine[0].disconnect();
    await expect(
      controller.stream(device('dev-noisy'), new FakeResponse().sse),
    ).resolves.toBeUndefined();
  });

  it('rejects malformed cursor and limit', async () => {
    expect(() => controller.page('-1')).toThrow(BadRequestException);
    expect(() => controller.page('abc')).toThrow(BadRequestException);
    expect(() => controller.page('0', '0')).toThrow(BadRequestException);
    expect(() => controller.page('0', '5000')).toThrow(BadRequestException);
    await expect(
      controller.stream(request(), new FakeResponse().sse, 'abc'),
    ).rejects.toThrow(BadRequestException);
  });

  it('a cursor from another database is a reset, not a silent no-op', async () => {
    events.record('agents', 'a', 'created', t0);
    const res = new FakeResponse();

    await controller.stream(request(), res.sse, String(events.head() + 5));

    expect(res.body).toContain('event: reset');
    expect(JSON.parse(dataLines(res.body)[0])).toEqual({
      cursor: events.head(),
    });
  });

  it('frees the slot when the stream throws after the headers went out', async () => {
    jest.spyOn(events, 'head').mockImplementationOnce(() => {
      throw new Error('database is locked');
    });
    await expect(
      controller.stream(request(), new FakeResponse().sse),
    ).rejects.toThrow('database is locked');

    // The slot and the subscription are both back, not leaked.
    expect(events.listenerCount()).toBe(0);
    const res = new FakeResponse();
    await controller.stream(request(), res.sse);
    expect(res.status).toBe(200);
  });

  it('the page form returns the same events as the stream replay', () => {
    events.record('agents', 'a', 'created', t0);
    events.record('agents', 'b', 'created', t0);
    const page = controller.page('0');
    expect(page.events.map((e) => e.entity_id)).toEqual(['a', 'b']);
    expect(page.cursor).toBe(events.head());
    expect(page.reset).toBe(false);
  });
});
