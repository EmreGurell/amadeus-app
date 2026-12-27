import {
  BadRequestException,
  ForbiddenException,
  NotFoundException,
} from '@nestjs/common';
import { createHash } from 'node:crypto';
import { deflateSync } from 'node:zlib';
import type { Response } from 'express';
import { createDb, type DrizzleDb } from '../db/client';
import { agentAvatars } from '../db/schema';
import { EventsService } from '../events/events.service';
import type {
  AuthenticatedRequest,
  RequestIdentity,
} from '../devices/auth-identity';
import { AVATAR_MAX_IMAGE_BYTES, readPngSize } from './agent-avatar';
import { AgentsController } from './agents.controller';
import { AVATAR_REV_COLUMNS, AgentsService } from './agents.service';

// --- PNG fixtures, built in code (no binary files in the repo) -------------

const CRC_TABLE = Array.from({ length: 256 }, (_, n) => {
  let c = n;
  for (let k = 0; k < 8; k++) c = c & 1 ? 0xedb88320 ^ (c >>> 1) : c >>> 1;
  return c >>> 0;
});

function crc32(bytes: Buffer): number {
  let c = 0xffffffff;
  for (const b of bytes) c = CRC_TABLE[(c ^ b) & 0xff] ^ (c >>> 8);
  return (c ^ 0xffffffff) >>> 0;
}

function chunk(type: string, data: Buffer): Buffer {
  const length = Buffer.alloc(4);
  length.writeUInt32BE(data.length);
  const typed = Buffer.concat([Buffer.from(type, 'latin1'), data]);
  const crc = Buffer.alloc(4);
  crc.writeUInt32BE(crc32(typed));
  return Buffer.concat([length, typed, crc]);
}

// A real, decodable 8-bit RGB PNG; `shade` varies the pixels so two
// fixtures of the same size get different revs. `extra` adds a private
// ancillary chunk of that many bytes to inflate the file size.
function makePng(width: number, height: number, shade = 0, extra = 0): Buffer {
  const ihdr = Buffer.alloc(13);
  ihdr.writeUInt32BE(width, 0);
  ihdr.writeUInt32BE(height, 4);
  ihdr[8] = 8; // bit depth
  ihdr[9] = 2; // colour type RGB
  const row = Buffer.concat([Buffer.from([0]), Buffer.alloc(width * 3, shade)]);
  const raw = Buffer.concat(Array.from({ length: height }, () => row));
  return Buffer.concat([
    Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]),
    chunk('IHDR', ihdr),
    ...(extra > 0 ? [chunk('prVt', Buffer.alloc(extra, 7))] : []),
    chunk('IDAT', deflateSync(raw)),
    chunk('IEND', Buffer.alloc(0)),
  ]);
}

function body(
  png: Buffer,
  source: unknown = { system: 'bible-strong', data: { seed: 'x' } },
) {
  return {
    image: { mime: 'image/png', base64: png.toString('base64') },
    source,
  } as never;
}

function sha16(bytes: Buffer): string {
  return createHash('sha256').update(bytes).digest('hex').slice(0, 16);
}

// --- request/response stubs -------------------------------------------------

function req(
  kind: RequestIdentity['kind'] = 'user',
  headers: Record<string, string> = {},
): AuthenticatedRequest {
  const identity = {
    kind,
    id: kind === 'device' || kind === 'user' ? 'x' : kind,
    name: kind,
  } as RequestIdentity;
  return {
    headers,
    amadeusIdentity: identity,
  } as unknown as AuthenticatedRequest;
}

class FakeResponse {
  statusCode = 0;
  headers: Record<string, string> = {};
  body: Buffer | undefined;
  ended = false;
  status(code: number) {
    this.statusCode = code;
    return this;
  }
  setHeader(name: string, value: string) {
    this.headers[name.toLowerCase()] = value;
    return this;
  }
  end(chunk?: Buffer) {
    this.body = chunk;
    this.ended = true;
    return this;
  }
  get res(): Response {
    return this as unknown as Response;
  }
}

describe('agent avatars', () => {
  let db: DrizzleDb;
  let events: EventsService;
  let service: AgentsService;
  let controller: AgentsController;
  let record: jest.SpyInstance;

  beforeEach(async () => {
    db = createDb(':memory:');
    events = new EventsService(db);
    service = new AgentsService(db, events);
    controller = new AgentsController(service);
    global.fetch = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    delete process.env.AMADEUS_GATEWAY_URL;
    delete process.env.AMADEUS_GATEWAY_TOKEN;
    await service.create({
      id: 'sage',
      name: 'Sage',
      persona: 'p',
      task: 't',
      brand: 'claude',
    });
    await service.create({
      id: 'hera',
      name: 'Hera',
      persona: 'p',
      task: 't',
      brand: 'codex',
    });
    record = jest.spyOn(events, 'record');
  });

  it('reads width and height from IHDR', () => {
    expect(readPngSize(makePng(256, 256))).toEqual({ width: 256, height: 256 });
    expect(readPngSize(makePng(40, 60))).toEqual({ width: 40, height: 60 });
    expect(
      readPngSize(Buffer.from('not a png at all, just text bytes')),
    ).toBeNull();
  });

  it('stores a valid PNG, serves it back and exposes avatar_rev', () => {
    const png = makePng(256, 256, 10);
    const result = controller.putAvatar('sage', body(png), req('user'));
    expect(result.rev).toBe(sha16(png));
    expect(result.rev).toMatch(/^[0-9a-f]{16}$/);
    expect(new Date(result.updated_at).toISOString()).toBe(result.updated_at);

    const stored = db.select().from(agentAvatars).all();
    expect(stored).toHaveLength(1);
    expect(stored[0]).toMatchObject({
      agent_id: 'sage',
      rev: result.rev,
      source_system: 'bible-strong',
      source_json: JSON.stringify({ seed: 'x' }),
    });
    expect(Buffer.compare(stored[0].image, png)).toBe(0);

    expect(service.get('sage').avatar_rev).toBe(result.rev);
    expect(service.get('hera').avatar_rev).toBeNull();
    expect(record).toHaveBeenCalledWith('agents', 'sage', 'updated');

    const res = new FakeResponse();
    controller.getAvatar('sage', undefined, req('user'), res.res);
    expect(res.statusCode).toBe(200);
    expect(res.headers['content-type']).toBe('image/png');
    expect(Buffer.compare(res.body!, png)).toBe(0);
  });

  it('accepts a null or missing source', () => {
    controller.putAvatar('sage', body(makePng(64, 64), null), req('user'));
    expect(db.select().from(agentAvatars).get()).toMatchObject({
      source_system: null,
      source_json: null,
    });
    controller.putAvatar(
      'hera',
      {
        image: {
          mime: 'image/png',
          base64: makePng(64, 64, 3).toString('base64'),
        },
      },
      req('local'),
    );
    expect(service.get('hera').avatar_rev).not.toBeNull();
  });

  it('is idempotent for the same PNG: same rev, 200, no rewrite, no event', () => {
    const png = makePng(128, 128, 20);
    const first = service.putAvatar('sage', body(png));
    record.mockClear();
    const second = service.putAvatar(
      'sage',
      body(png, { system: 'other-system', data: 1 }),
    );
    expect(second).toEqual(first);
    expect(record).not.toHaveBeenCalled();
    expect(db.select().from(agentAvatars).get()?.source_system).toBe(
      'bible-strong',
    );
  });

  it('replaces the avatar when the PNG changes', () => {
    const first = service.putAvatar('sage', body(makePng(128, 128, 1)));
    const second = service.putAvatar('sage', body(makePng(128, 128, 2)));
    expect(second.rev).not.toBe(first.rev);
    expect(db.select().from(agentAvatars).all()).toHaveLength(1);
    expect(service.get('sage').avatar_rev).toBe(second.rev);
  });

  describe('rejects with 400', () => {
    const corruptSignature = () => {
      const png = makePng(64, 64);
      png[1] = 0x51;
      return png;
    };
    const cases: [string, () => unknown][] = [
      ['broken signature', () => body(corruptSignature())],
      [
        'broken IHDR',
        () => {
          const png = makePng(64, 64);
          png.write('IHDX', 12, 'latin1');
          return body(png);
        },
      ],
      ['non-square', () => body(makePng(64, 48))],
      ['600x600', () => body(makePng(600, 600))],
      ['20x20', () => body(makePng(20, 20))],
      ['300 KiB PNG', () => body(makePng(64, 64, 0, 300 * 1024))],
      [
        'wrong mime',
        () => ({
          image: {
            mime: 'image/jpeg',
            base64: makePng(64, 64).toString('base64'),
          },
        }),
      ],
      ['missing image', () => ({ source: null })],
      [
        'corrupt base64',
        () => ({ image: { mime: 'image/png', base64: 'iVBO$$==' } }),
      ],
      [
        'base64 with bad padding',
        () => ({ image: { mime: 'image/png', base64: 'iVBORw0' } }),
      ],
      [
        'source over 256 KiB',
        () =>
          body(makePng(64, 64), {
            system: 'bible-strong',
            data: 'x'.repeat(257 * 1024),
          }),
      ],
      [
        'source.system uppercase',
        () => body(makePng(64, 64), { system: 'Bible', data: {} }),
      ],
      ['source.system missing', () => body(makePng(64, 64), { data: {} })],
      [
        'source.system too long',
        () => body(makePng(64, 64), { system: 'a'.repeat(65) }),
      ],
      ['source not an object', () => body(makePng(64, 64), 'bible-strong')],
      [
        'base64 is a number',
        () => ({ image: { mime: 'image/png', base64: 12345 } }),
      ],
      [
        'base64 is an object',
        () => ({ image: { mime: 'image/png', base64: { data: 'iVBO' } } }),
      ],
      [
        'mime missing',
        () => ({ image: { base64: makePng(64, 64).toString('base64') } }),
      ],
    ];
    it.each(cases)('%s', (_name, build) => {
      expect(() =>
        controller.putAvatar('sage', build() as never, req('user')),
      ).toThrow(BadRequestException);
      expect(db.select().from(agentAvatars).all()).toHaveLength(0);
    });

    it('accepts the 32 and 512 boundaries', () => {
      expect(() =>
        service.putAvatar('sage', body(makePng(32, 32))),
      ).not.toThrow();
      expect(() =>
        service.putAvatar('hera', body(makePng(512, 512))),
      ).not.toThrow();
    });

    // The prVt chunk is stored raw (never deflated), so the file size is
    // exact. 256 KiB + 1 still fits under the base64 length pre-check
    // (ceil(n / 3) * 4 is the same for both sizes), so only the decoded-byte
    // check can reject it.
    const pngOfSize = (bytes: number) => {
      const png = makePng(64, 64, 0, bytes - makePng(64, 64).length - 12);
      expect(png.length).toBe(bytes);
      return png;
    };

    it('accepts a PNG of exactly 256 KiB after decoding', () => {
      const png = pngOfSize(AVATAR_MAX_IMAGE_BYTES);
      const { rev } = controller.putAvatar('sage', body(png), req('user'));
      expect(rev).toBe(sha16(png));
    });

    it('rejects a PNG of 256 KiB + 1 after decoding', () => {
      const png = pngOfSize(AVATAR_MAX_IMAGE_BYTES + 1);
      expect(png.toString('base64')).toHaveLength(
        pngOfSize(AVATAR_MAX_IMAGE_BYTES).toString('base64').length,
      );
      expect(() =>
        controller.putAvatar('sage', body(png), req('user')),
      ).toThrow(new BadRequestException('PNG 256 KiB sınırını aşıyor'));
      expect(db.select().from(agentAvatars).all()).toHaveLength(0);
    });
  });

  it('returns 404 for an unknown agent on PUT, DELETE and GET', () => {
    expect(() =>
      controller.putAvatar('ghost', body(makePng(64, 64)), req('user')),
    ).toThrow(NotFoundException);
    expect(() => controller.deleteAvatar('ghost', req('user'))).toThrow(
      NotFoundException,
    );
    expect(() =>
      controller.getAvatar(
        'ghost',
        undefined,
        req('user'),
        new FakeResponse().res,
      ),
    ).toThrow(NotFoundException);
  });

  it('returns 404 on GET when the agent has no avatar', () => {
    expect(() =>
      controller.getAvatar(
        'sage',
        undefined,
        req('user'),
        new FakeResponse().res,
      ),
    ).toThrow(NotFoundException);
  });

  it('forbids device (and reviewer) identities from PUT and DELETE but lets a device GET', () => {
    const png = makePng(64, 64);
    for (const kind of ['device', 'reviewer'] as const) {
      expect(() => controller.putAvatar('sage', body(png), req(kind))).toThrow(
        ForbiddenException,
      );
      expect(() => controller.deleteAvatar('sage', req(kind))).toThrow(
        ForbiddenException,
      );
    }
    expect(db.select().from(agentAvatars).all()).toHaveLength(0);

    // Allow-list: a kind nobody has approved for writes yet is denied.
    const unknown = req('user');
    (unknown.amadeusIdentity as { kind: string }).kind = 'future-kind';
    expect(() => controller.putAvatar('sage', body(png), unknown)).toThrow(
      ForbiddenException,
    );
    expect(() => controller.deleteAvatar('sage', unknown)).toThrow(
      ForbiddenException,
    );

    controller.putAvatar('sage', body(png), req('legacy'));
    const res = new FakeResponse();
    controller.getAvatar('sage', undefined, req('device'), res.res);
    expect(res.statusCode).toBe(200);
    expect(Buffer.compare(res.body!, png)).toBe(0);
  });

  it('sets ETag, nosniff and CSP and answers If-None-Match with 304', () => {
    const { rev } = service.putAvatar('sage', body(makePng(64, 64)));
    const res = new FakeResponse();
    controller.getAvatar(
      'sage',
      undefined,
      req('device', { 'if-none-match': `W/"zzz", "${rev}"` }),
      res.res,
    );
    expect(res.statusCode).toBe(304);
    expect(res.body).toBeUndefined();
    expect(res.headers).toMatchObject({
      etag: `"${rev}"`,
      'x-content-type-options': 'nosniff',
      'content-security-policy': "default-src 'none'",
    });

    const miss = new FakeResponse();
    controller.getAvatar(
      'sage',
      undefined,
      req('device', { 'if-none-match': '"other"' }),
      miss.res,
    );
    expect(miss.statusCode).toBe(200);
  });

  it('answers If-None-Match: * with 304', () => {
    service.putAvatar('sage', body(makePng(64, 64)));
    const res = new FakeResponse();
    controller.getAvatar(
      'sage',
      undefined,
      req('user', { 'if-none-match': '*' }),
      res.res,
    );
    expect(res.statusCode).toBe(304);
    expect(res.body).toBeUndefined();
  });

  it('returns 404 on GET after the avatar is deleted', () => {
    service.putAvatar('sage', body(makePng(64, 64)));
    controller.deleteAvatar('sage', req('user'));
    expect(() =>
      controller.getAvatar(
        'sage',
        undefined,
        req('user'),
        new FakeResponse().res,
      ),
    ).toThrow(NotFoundException);
  });

  it('never sends avatar_rev to the gateway', async () => {
    service.putAvatar('sage', body(makePng(64, 64)));
    const fetchMock = global.fetch as jest.Mock;
    fetchMock.mockClear();
    await service.update('sage', { name: 'Renamed' });
    await service.create({
      id: 'iris',
      name: 'Iris',
      persona: 'p',
      task: 't',
      brand: 'claude',
    });
    const bodies = fetchMock.mock.calls
      .map(([, init]) => (init as RequestInit | undefined)?.body)
      .filter((b): b is string => typeof b === 'string');
    expect(bodies.length).toBeGreaterThanOrEqual(2);
    for (const sent of bodies) {
      expect(sent).not.toContain('avatar_rev');
      expect(JSON.parse(sent)).not.toHaveProperty('avatar_rev');
    }
  });

  it('marks the response immutable only when ?rev matches the current rev', () => {
    const { rev } = service.putAvatar('sage', body(makePng(64, 64)));
    const hit = new FakeResponse();
    controller.getAvatar('sage', rev, req('user'), hit.res);
    expect(hit.headers['cache-control']).toBe(
      'private, max-age=31536000, immutable',
    );

    const stale = new FakeResponse();
    controller.getAvatar('sage', '0000000000000000', req('user'), stale.res);
    expect(stale.headers['cache-control']).toBe('private, no-cache');

    const none = new FakeResponse();
    controller.getAvatar('sage', undefined, req('user'), none.res);
    expect(none.headers['cache-control']).toBe('private, no-cache');
  });

  it('DELETE removes the avatar, records an event once and stays 200 when nothing is stored', () => {
    service.putAvatar('sage', body(makePng(64, 64)));
    record.mockClear();
    expect(controller.deleteAvatar('sage', req('user'))).toEqual({
      status: 'deleted',
    });
    expect(record).toHaveBeenCalledWith('agents', 'sage', 'updated');
    expect(service.get('sage').avatar_rev).toBeNull();
    record.mockClear();
    expect(controller.deleteAvatar('sage', req('user'))).toEqual({
      status: 'deleted',
    });
    expect(record).not.toHaveBeenCalled();
  });

  it('deleting the agent deletes its avatar', async () => {
    service.putAvatar('sage', body(makePng(64, 64)));
    service.putAvatar('hera', body(makePng(64, 64, 9)));
    await service.remove('sage');
    expect(
      db.select({ agent_id: agentAvatars.agent_id }).from(agentAvatars).all(),
    ).toEqual([{ agent_id: 'hera' }]);
    // Re-creating the same id must not resurrect the old avatar.
    const view = await service.create({
      id: 'sage',
      name: 'Sage',
      persona: 'p',
      task: 't',
      brand: 'claude',
    });
    expect(view.avatar_rev).toBeNull();
  });

  it('list() maps avatar_rev per agent using a projection without the blob', () => {
    const { rev } = service.putAvatar('hera', body(makePng(64, 64, 5)));
    expect(Object.keys(AVATAR_REV_COLUMNS).sort()).toEqual(['agent_id', 'rev']);

    const select = jest.spyOn(db, 'select');
    const list = service.list();
    expect(list.find((a) => a.id === 'hera')?.avatar_rev).toBe(rev);
    expect(list.find((a) => a.id === 'sage')?.avatar_rev).toBeNull();
    const projections = select.mock.calls.map((call) => call[0]);
    expect(projections).toContain(AVATAR_REV_COLUMNS);
    for (const projection of projections) {
      expect(Object.values(projection ?? {})).not.toContain(agentAvatars.image);
    }

    select.mockClear();
    expect(service.get('hera').avatar_rev).toBe(rev);
    expect(select.mock.calls.map((call) => call[0])).toContain(
      AVATAR_REV_COLUMNS,
    );
  });

  it('create/update responses carry avatar_rev too', async () => {
    const { rev } = service.putAvatar('sage', body(makePng(64, 64)));
    expect((await service.update('sage', { name: 'Renamed' })).avatar_rev).toBe(
      rev,
    );
  });
});
