import http from 'node:http';
import type { AddressInfo } from 'node:net';
import express from 'express';
import type { RequestIdentity } from './devices/auth-identity';
import { Logger } from '@nestjs/common';
import {
  deviceMayCall,
  deviceResumeUpdateBody,
  deviceStreamBody,
  deviceUploadRefusal,
  gatewayProxyMiddleware,
  topLevelKeys,
  type ChatConversations,
} from './gateway-proxy';

const OWNER: RequestIdentity = { kind: 'user', id: 'u1', name: 'owner' };
const DEVICE: RequestIdentity = { kind: 'device', id: 'd1', name: 'phone' };
const LEGACY: RequestIdentity = {
  kind: 'legacy',
  id: 'legacy',
  name: 'legacy',
};
const REVIEWER: RequestIdentity = {
  kind: 'reviewer',
  id: 'reviewer',
  name: 'reviewer',
};

interface Seen {
  method?: string;
  url?: string;
  headers: http.IncomingHttpHeaders;
  body: Buffer;
}

function listen(server: http.Server): Promise<number> {
  return new Promise((resolve) =>
    server.listen(0, '127.0.0.1', () =>
      resolve((server.address() as AddressInfo).port),
    ),
  );
}

function close(server: http.Server): Promise<void> {
  server.closeAllConnections();
  return new Promise((resolve) => server.close(() => resolve()));
}

function request(
  port: number,
  options: http.RequestOptions,
  body?: Buffer | string,
): Promise<{
  status: number;
  headers: http.IncomingHttpHeaders;
  body: Buffer;
}> {
  return new Promise((resolve, reject) => {
    const call = http.request(
      { host: '127.0.0.1', port, ...options },
      (res) => {
        const chunks: Buffer[] = [];
        res.on('data', (chunk: Buffer) => chunks.push(chunk));
        res.on('end', () =>
          resolve({
            status: res.statusCode ?? 0,
            headers: res.headers,
            body: Buffer.concat(chunks),
          }),
        );
      },
    );
    call.on('error', reject);
    call.end(body);
  });
}

describe('gateway proxy', () => {
  let gateway: http.Server;
  let front: http.Server;
  let frontPort: number;
  let seen: Seen[];
  let onGateway: (req: http.IncomingMessage, res: http.ServerResponse) => void;
  const sessions = new Map<string, RequestIdentity>([
    ['owner-session', OWNER],
    ['device-token', DEVICE],
    ['legacy-token', LEGACY],
    ['reviewer-token', REVIEWER],
  ]);
  const previous = {
    AMADEUS_GATEWAY_URL: process.env.AMADEUS_GATEWAY_URL,
    AMADEUS_GATEWAY_TOKEN: process.env.AMADEUS_GATEWAY_TOKEN,
  };

  // The backend's chat rows a device's conversation_id may name.
  const chatRows = new Set([7, 123456]);
  const chats: ChatConversations = {
    chatSessionExists: (id) => chatRows.has(id),
  };

  function start(
    env: NodeJS.ProcessEnv = { AMADEUS_GATEWAY_PROXY: 'on' },
    // null: the proxy is given no chat rows at all.
    conversations: ChatConversations | null = chats,
  ) {
    const app = express();
    app.use(
      gatewayProxyMiddleware(
        { authenticateSessionToken: (token) => sessions.get(token) },
        env,
        conversations ?? undefined,
      ),
    );
    app.use((_req, res) => res.status(404).json({ reached: 'nest' }));
    front = http.createServer(app);
    return listen(front).then((port) => (frontPort = port));
  }

  beforeEach(async () => {
    seen = [];
    onGateway = (req, res) => {
      res.setHeader('content-type', 'application/json');
      res.end('{"ok":true}');
    };
    gateway = http.createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on('data', (chunk: Buffer) => chunks.push(chunk));
      req.on('end', () => {
        seen.push({
          method: req.method,
          url: req.url,
          headers: req.headers,
          body: Buffer.concat(chunks),
        });
        onGateway(req, res);
      });
    });
    const gatewayPort = await listen(gateway);
    process.env.AMADEUS_GATEWAY_URL = `http://127.0.0.1:${gatewayPort}`;
    process.env.AMADEUS_GATEWAY_TOKEN = 'gateway-secret';
  });

  afterEach(async () => {
    await close(front);
    await close(gateway);
    for (const [key, value] of Object.entries(previous)) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
  });

  it('forwards an owner session with the gateway token, never the client credential', async () => {
    await start();
    const res = await request(
      frontPort,
      {
        method: 'POST',
        path: '/gateway/v1/chat/stream?x=1',
        headers: {
          authorization: 'Bearer owner-session',
          'content-type': 'application/json',
          cookie: 'a=b',
          'x-forwarded-for': '1.2.3.4',
          'idempotency-key': 'k1',
        },
      },
      '{"message":"merhaba"}',
    );
    expect(res.status).toBe(200);
    expect(res.body.toString()).toBe('{"ok":true}');
    expect(seen).toHaveLength(1);
    expect(seen[0].method).toBe('POST');
    expect(seen[0].url).toBe('/v1/chat/stream?x=1');
    expect(seen[0].body.toString()).toBe('{"message":"merhaba"}');
    expect(seen[0].headers.authorization).toBe('Bearer gateway-secret');
    expect(seen[0].headers['idempotency-key']).toBe('k1');
    expect(seen[0].headers['content-type']).toBe('application/json');
    expect(seen[0].headers.cookie).toBeUndefined();
    expect(seen[0].headers['x-forwarded-for']).toBeUndefined();
  });

  it('passes a binary upload through byte for byte', async () => {
    await start();
    const bytes = Buffer.from([0, 255, 10, 13, 128, 7, 0, 200]);
    await request(
      frontPort,
      {
        method: 'POST',
        path: '/gateway/v1/attachments',
        headers: {
          authorization: 'Bearer owner-session',
          'content-type': 'image/png',
          'content-disposition': 'attachment; filename="a.png"',
          'content-length': bytes.length,
        },
      },
      bytes,
    );
    expect(seen[0].body.equals(bytes)).toBe(true);
    expect(seen[0].headers['content-disposition']).toBe(
      'attachment; filename="a.png"',
    );
  });

  it('refuses requests that are neither an owner session nor a device and never reaches the gateway', async () => {
    await start();
    const cases: Array<Record<string, string>> = [
      {},
      { authorization: 'Bearer nope' },
      { authorization: 'Bearer legacy-token' },
      { authorization: 'Bearer reviewer-token' },
      { authorization: 'owner-session' },
    ];
    for (const headers of cases) {
      const res = await request(frontPort, {
        method: 'GET',
        path: '/gateway/v1/rooms',
        headers,
      });
      expect(res.status).toBe(401);
    }
    expect(seen).toHaveLength(0);
  });

  describe('paired devices', () => {
    const device = { authorization: 'Bearer device-token' };
    let log: jest.SpyInstance;

    beforeEach(() => {
      log = jest.spyOn(Logger.prototype, 'log').mockImplementation(() => {});
    });
    afterEach(() => log.mockRestore());

    it.each([
      ['POST', '/gateway/v1/chat/stream'],
      ['GET', '/gateway/v1/chat/turns'],
      ['GET', '/gateway/v1/chat/turns?limit=5'],
      ['GET', '/gateway/v1/chat/turns/t1/events?after=3'],
      ['POST', '/gateway/v1/chat/turns/t1/cancel'],
      ['POST', '/gateway/v1/chat/turns/t1/ack'],
      ['POST', '/gateway/v1/harness/approvals/a1'],
      ['GET', '/gateway/v1/chat/approval-mode?cli_session_id=c1'],
      ['GET', '/gateway/v1/chat/subagents?session_id=s'],
      ['POST', '/gateway/v1/rooms/r1/agents/coder/interrupt'],
      ['GET', '/gateway/v1/chat/attachment-capabilities'],
      ['GET', '/gateway/v1/models?brand=claude'],
      ['POST', '/gateway/v1/vault/search'],
      ['GET', '/gateway/v1/vault/search/status'],
      ['GET', '/gateway/v1/vault/browse?path=Ev'],
      ['GET', '/gateway/v1/notes/file?path=Ev%2Fa.md'],
      ['GET', '/gateway/v1/notes/search?q=x'],
      ['GET', '/gateway/v1/notes/links?path=a.md'],
      ['GET', '/gateway/v1/harness/memory'],
    ])('lets a device call %s %s through', async (method, path) => {
      await start();
      const res = await request(
        frontPort,
        { method, path, headers: device },
        method === 'POST' ? '{"decision":"once"}' : undefined,
      );
      expect(res.status).toBe(200);
      expect(seen).toHaveLength(1);
      expect(seen[0].headers.authorization).toBe('Bearer gateway-secret');
    });

    it.each([
      ['PUT', '/gateway/v1/chat/approval-mode'],
      ['POST', '/gateway/v1/chat/permission-preset'],
      ['POST', '/gateway/v1/models'],
      ['DELETE', '/gateway/v1/models'],
      ['GET', '/gateway/v1/models/'],
      ['GET', '/gateway/v1/models/x'],
      ['GET', '/gateway/v1/models-all'],
      ['GET', '/gateway/v1/providers'],
      ['GET', '/gateway/v1/chat/stream'],
      ['POST', '/gateway/v1/chat/turns'],
      ['DELETE', '/gateway/v1/chat/turns/t1/events'],
      ['POST', '/gateway/v1/chat/turns/t1/events'],
      ['GET', '/gateway/v1/chat/turns/t1/cancel'],
      ['GET', '/gateway/v1/chat/turns/t1'],
      ['GET', '/gateway/v1/chat/turns//events'],
      ['GET', '/gateway/v1/chat/turns/a/b/events'],
      ['POST', '/gateway/v1/chat/subagents/ack'],
      ['POST', '/gateway/v1/chat/subagents'],
      ['POST', '/gateway/v1/harness/turns/t1/interrupt'],
      ['POST', '/gateway/v1/harness/turns/t1/interrupt?cancel_queued=1'],
      ['GET', '/gateway/v1/rooms/r1/agents/coder/interrupt'],
      ['POST', '/gateway/v1/rooms//agents/coder/interrupt'],
      ['POST', '/gateway/v1/rooms/r1/agents//interrupt'],
      ['POST', '/gateway/v1/rooms/r1/agents/a/b/interrupt'],
      ['POST', '/gateway/v1/rooms/r1/agents/coder/close'],
      ['POST', '/gateway/v1/rooms/r1/close'],
      ['GET', '/gateway/v1/harness/turns/t1/interrupt'],
      ['POST', '/gateway/v1/harness/turns//interrupt'],
      ['POST', '/gateway/v1/harness/turns/a/b/interrupt'],
      ['POST', '/gateway/v1/harness/allowlist'],
      ['GET', '/gateway/v1/harness/approvals/a1'],
      ['POST', '/gateway/v1/harness/approvals/a1/extra'],
      ['GET', '/gateway/v1/harness/approvals/a1/answer'],
      ['POST', '/gateway/v1/harness/approvals/a1/answer/x'],
      ['POST', '/gateway/v1/harness/approvals//answer'],
      ['POST', '/gateway/v1/harness/turns/t1/steer'],
      ['GET', '/gateway/v1/accounts'],
      ['GET', '/gateway/v1/vault/search'],
      ['POST', '/gateway/v1/vault/search/status'],
      ['POST', '/gateway/v1/vault/search/'],
      ['POST', '/gateway/v1/vault/search/other'],
      ['POST', '/gateway/v1/vault/browse'],
      ['GET', '/gateway/v1/vault/resolve'],
      ['POST', '/gateway/v1/notes/file'],
      ['PUT', '/gateway/v1/notes/file'],
      ['DELETE', '/gateway/v1/notes/file'],
      ['POST', '/gateway/v1/notes/append'],
      ['GET', '/gateway/v1/notes/changes'],
      ['POST', '/gateway/v1/notes/changes/c1/undo'],
      ['GET', '/gateway/v1/notes/location'],
      ['PUT', '/gateway/v1/notes/location'],
      ['PUT', '/gateway/v1/harness/memory'],
      ['POST', '/gateway/v1/harness/memory/forget'],
      ['GET', '/gateway/v1/harness/memory-review'],
      ['GET', '/gateway/v1/memory/pending'],
      ['POST', '/gateway/v1/vault/sync'],
      ['POST', '/gateway/v1/rooms'],
      ['POST', '/gateway/v1/rooms/r1/messages'],
      ['GET', '/gateway/v1/chat/stream/../approval-mode'],
      ['GET', '/gateway/'],
    ])(
      'refuses %s %s for a device without reaching the gateway',
      async (method, path) => {
        await start();
        const res = await request(frontPort, { method, path, headers: device });
        expect([400, 403]).toContain(res.status);
        expect(seen).toHaveLength(0);
      },
    );

    it.each(['FULL_AUTO', 'plan', 'bogus', 1, true])(
      'refuses a device chat turn that sets approval_mode %p',
      async (mode) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/chat/stream',
            headers: { ...device, 'content-type': 'application/json' },
          },
          JSON.stringify({ prompt: 'hi', approval_mode: mode }),
        );
        expect(res.status).toBe(403);
        expect(seen).toHaveLength(0);
      },
    );

    it.each(['not json', '[]', '"x"', ''])(
      'refuses a device chat turn with the body %p',
      async (body) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/chat/stream',
            headers: device,
          },
          body,
        );
        expect(res.status).toBe(403);
        expect(seen).toHaveLength(0);
      },
    );

    it('forwards a device chat turn body unchanged when the mode is a known one or absent', async () => {
      await start();
      for (const extra of [
        {},
        { approval_mode: 'ask' },
        { approval_mode: 'auto_risky' },
        { approval_mode: 'full_auto' },
        { approval_mode: '' },
      ]) {
        seen = [];
        const body = JSON.stringify({ prompt: 'héllo', ...extra });
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/chat/stream',
            headers: { ...device, 'content-type': 'application/json' },
          },
          body,
        );
        expect(res.status).toBe(200);
        expect(seen[0].body.toString('utf8')).toBe(body);
      }
    });

    it.each([
      [200, '{"session_id":"chat-stream:1","mode":"ask"}'],
      [200, '{"session_id":"chat-stream:1","mode":"auto_risky"}'],
      [200, '{"session_id":"chat-stream:1","mode":"full_auto"}'],
      [403, ''],
      [403, '[]'],
      [403, '{"session_id":"s"}'],
      [403, '{"mode":"ask"}'],
      [403, '{"session_id":"","mode":"ask"}'],
      [403, '{"session_id":7,"mode":"ask"}'],
      [403, '{"session_id":"s","mode":"plan"}'],
      [403, '{"session_id":"s","mode":"ask","extra":1}'],
      [403, '{"session_id":"s","mode":"ask","MODE":"full_auto"}'],
    ])(
      'answers %i to a device mode change with the body %s',
      async (status, body) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/chat/approval-mode',
            headers: device,
          },
          body,
        );
        expect(res.status).toBe(status);
        expect(seen.map((call) => call.body.toString('utf8'))).toEqual(
          status === 200 ? [body] : [],
        );
      },
    );

    it.each(['once', 'always', 'deny'])(
      'lets a device answer an approval with %s',
      async (decision) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/harness/approvals/a1',
            headers: { ...device, 'content-type': 'application/json' },
          },
          JSON.stringify({ decision }),
        );
        expect(res.status).toBe(200);
        expect(seen[0].body.toString('utf8')).toBe(
          JSON.stringify({ decision }),
        );
      },
    );

    it.each([
      { decision: 'once', mode: 'default' },
      { decision: 'once', mode: 'acceptEdits' },
      { decision: 'deny', message: 'note' },
      { decision: 'deny', message: '😀'.repeat(2000) },
    ])('lets a device send plan fields %j', async (payload) => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1',
          headers: { ...device, 'content-type': 'application/json' },
        },
        JSON.stringify(payload),
      );
      expect(res.status).toBe(200);
      expect(seen[0].body.toString('utf8')).toBe(JSON.stringify(payload));
    });

    it.each([
      JSON.stringify({ decision: 'session' }),
      JSON.stringify({ decision: 'always', mode: 'default' }),
      JSON.stringify({ decision: 'always', message: 'note' }),
      JSON.stringify({ decision: 'session', message: 'note' }),
      JSON.stringify({ decision: 'deny', mode: 'default' }),
      JSON.stringify({ decision: 'deny', mode: 'acceptEdits' }),
      JSON.stringify({ decision: 'once', message: 'note' }),
      JSON.stringify({ decision: 'once', mode: 'full_auto' }),
      JSON.stringify({ decision: 'once', mode: 'AcceptEdits' }),
      JSON.stringify({ decision: 'once', mode: '' }),
      JSON.stringify({ decision: 'once', mode: null }),
      JSON.stringify({ decision: 'once', mode: true }),
      JSON.stringify({ decision: 'once', mode: ['default'] }),
      JSON.stringify({ decision: 'deny', message: '' }),
      JSON.stringify({ decision: 'deny', message: null }),
      JSON.stringify({ decision: 'deny', message: 5 }),
      JSON.stringify({ decision: 'deny', message: ['note'] }),
      JSON.stringify({ decision: 'deny', message: 'x'.repeat(2001) }),
      // 2001 code points (4002 UTF-16 units): counted by code point.
      JSON.stringify({ decision: 'deny', message: '😀'.repeat(2001) }),
      JSON.stringify({ decision: 'once', Mode: 'default' }),
      JSON.stringify({ decision: 'deny', Message: 'note' }),
      JSON.stringify({ decision: 'once', extra: 1 }),
      JSON.stringify({}),
      'nope',
    ])('refuses a device approval with the body %s', async (body) => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1',
          headers: device,
        },
        body,
      );
      expect(res.status).toBe(403);
      expect(seen).toHaveLength(0);
    });

    it.each([
      { answers: { 'Hangi veritabanı?': 'Postgres' } },
      {
        answers: {
          'Hangi veritabanı?': 'Kendi metnim',
          'Hangi testler?': ['Birim', 'Yük'],
        },
      },
      { answers: { 'Soru?': 'x'.repeat(2000) } },
      // The gateway's answerValue limit (TestAnswerValueLimitMatchesTheDeviceProxy):
      // Go's TrimSpace first, then code points.
      { answers: { 'Soru?': 'x'.repeat(2000) + ' \t\n' } },
      { answers: { 'Soru?': '\u00a0' + 'x'.repeat(2000) + '\u0085' } },
      { answers: { 'Soru?': '\u{1F600}'.repeat(2000) } },
      { answers: { 'Soru?': ['\u{1F600}'.repeat(2000) + ' '] } },
      { answers: { 'Soru?': 'a' }, dismissed: false },
      { dismissed: true },
      // A plugin install card (H8.2-4): exactly this shape.
      { installed: { plugin_id: 'p-1_a.b:c' } },
    ])('lets a device answer a question with %j', async (payload) => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1/answer',
          headers: { ...device, 'content-type': 'application/json' },
        },
        JSON.stringify(payload),
      );
      expect(res.status).toBe(200);
      expect(seen[0].body.toString('utf8')).toBe(JSON.stringify(payload));
    });

    it.each([
      JSON.stringify({ decision: 'once' }),
      JSON.stringify({ decision: 'always' }),
      JSON.stringify({ dismissed: false }),
      JSON.stringify({ dismissed: 'true' }),
      JSON.stringify({ answers: {} }),
      JSON.stringify({ answers: [] }),
      JSON.stringify({ answers: { 'Soru?': '' } }),
      JSON.stringify({ answers: { 'Soru?': '   ' } }),
      JSON.stringify({ answers: { 'Soru?': 5 } }),
      JSON.stringify({ answers: { 'Soru?': [] } }),
      JSON.stringify({ answers: { 'Soru?': ['a', 7] } }),
      JSON.stringify({ answers: { 'Soru?': ['a', 'b', 'c', 'd', 'e', 'f'] } }),
      JSON.stringify({ answers: { 'Soru?': 'x'.repeat(2001) } }),
      JSON.stringify({ answers: { 'Soru?': ['x'.repeat(2001)] } }),
      JSON.stringify({ answers: { 'Soru?': '\u{1F600}'.repeat(2001) } }),
      // U+FEFF is not space to Go: 2001 code points.
      JSON.stringify({ answers: { 'Soru?': 'x'.repeat(2000) + '\ufeff' } }),
      JSON.stringify({ answers: { 'Soru?': ' \u3000 ' } }),
      JSON.stringify({ answers: { '': 'a' } }),
      JSON.stringify({ answers: { a: '1', b: '2', c: '3', d: '4', e: '5' } }),
      JSON.stringify({ answers: { 'Soru?': 'a' }, dismissed: true }),
      JSON.stringify({ Answers: { 'Soru?': 'a' } }),
      JSON.stringify({ Dismissed: true }),
      JSON.stringify({}),
      JSON.stringify({ answers: null }),
      JSON.stringify({ answers: null, dismissed: true }),
      JSON.stringify({ answers: { 'Soru?': 'a' }, dismissed: null }),
      JSON.stringify({ answers: { 'Soru?': 'a' }, dismissed: 'false' }),
      JSON.stringify({ dismissed: true, extra: 1 }),
      JSON.stringify({ answers: { 'Soru?': 'a' }, extra: 1 }),
      // The plugin install answer: nothing but {"installed": {"plugin_id"}}.
      JSON.stringify({ installed: {} }),
      JSON.stringify({ installed: { plugin_id: '' } }),
      JSON.stringify({ installed: { plugin_id: 5 } }),
      JSON.stringify({ installed: { plugin_id: 'a/b' } }),
      JSON.stringify({ installed: { plugin_id: '../x' } }),
      JSON.stringify({ installed: { plugin_id: 'a'.repeat(129) } }),
      JSON.stringify({ installed: { plugin_id: 'p1', extra: 1 } }),
      JSON.stringify({ installed: { plugin_id: 'p1' }, dismissed: true }),
      JSON.stringify({ installed: { plugin_id: 'p1' }, answers: { 'Soru?': 'a' } }),
      JSON.stringify({ installed: { PLUGIN_ID: 'p1' } }),
      JSON.stringify({ Installed: { plugin_id: 'p1' } }),
      JSON.stringify({ installed: 'p1' }),
      JSON.stringify({ installed: ['p1'] }),
      JSON.stringify({ installed: null }),
      JSON.stringify({ installed: true }),
      JSON.stringify({ dismissed: null }),
      'null',
      JSON.stringify([{ dismissed: true }]),
      JSON.stringify({ dismissed: true }) + ' {"dismissed":true}',
      JSON.stringify({ dismissed: true }) + 'x',
      'nope',
    ])('refuses a device question answer with the body %s', async (body) => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1/answer',
          headers: device,
        },
        body,
      );
      expect(res.status).toBe(403);
      expect(seen).toHaveLength(0);
    });

    it('refuses a device question answer over the gateway body limit', async () => {
      await start();
      const body = JSON.stringify({ answers: { 'Soru?': 'a' } });
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1/answer',
          headers: device,
        },
        body + ' '.repeat(256 * 1024 - body.length + 1),
      );
      expect(res.status).toBe(403);
      expect(seen).toHaveLength(0);
    });

    it('keeps a question answer off the decision path and a decision off the answer path', async () => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1',
          headers: device,
        },
        JSON.stringify({ answers: { 'Soru?': 'a' } }),
      );
      expect(res.status).toBe(403);
      expect(seen).toHaveLength(0);
    });

    it('lets the owner answer an approval with always', async () => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/harness/approvals/a1',
          headers: { authorization: 'Bearer owner-session' },
        },
        JSON.stringify({ decision: 'always' }),
      );
      expect(res.status).toBe(200);
    });

    it.each([
      '{"APPROVAL_MODE":"full_auto"}',
      '{"Approval_Mode":"full_auto"}',
      '{"approval_mode":"full_auto","approval_mode":null}',
      '{"approval_mode":"full_auto","APPROVAL_MODE":""}',
      '{"prompt":"x","approval_mode":"ask","approval_mode":"full_auto"}',
      '{"approval_mode":"ask","approval_modé":"full_auto"}',
    ])(
      'keeps the device chat turn body %s from smuggling a mode',
      async (body) => {
        await start();
        const res = await request(
          frontPort,
          { method: 'POST', path: '/gateway/v1/chat/stream', headers: device },
          body,
        );
        if (res.status === 200) {
          // Forwarded only in a form with one unambiguous value.
          const keys = topLevelKeys(seen[0].body.toString('utf8'))!;
          expect(keys.filter((key) => /approval/i.test(key))).toEqual([
            'approval_mode',
          ]);
        } else {
          expect(res.status).toBe(403);
          expect(seen).toHaveLength(0);
        }
      },
    );

    it.each([
      '{"decision":"once","DECISION":"always"}',
      '{"decision":"always","decision":"once"}',
      '{"decision":"once","decision":"always"}',
      '{"Decision":"once"}',
      '{"deciſion":"always","decision":"once"}',
      '{"decision":"once","extra":1}',
      '{"decision":"once","mode":"default","MODE":"acceptEdits"}',
      '{"decision":"deny","message":"a","MESSAGE":"b"}',
      '{"decision":"once","mode":"full_auto","mode":"default"}',
    ])(
      'keeps the device approval body %s from smuggling a decision',
      async (body) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/harness/approvals/a1',
            headers: device,
          },
          body,
        );
        if (res.status === 200) {
          const keys = topLevelKeys(seen[0].body.toString('utf8'))!;
          expect(new Set(keys.map((key) => key.toLowerCase())).size).toBe(
            keys.length,
          );
          expect(keys).toContain('decision');
        } else {
          expect(res.status).toBe(403);
          expect(seen).toHaveLength(0);
        }
      },
    );

    it('refuses an oversized device chat turn body', async () => {
      await start();
      const res = await request(
        frontPort,
        { method: 'POST', path: '/gateway/v1/chat/stream', headers: device },
        Buffer.alloc(4 * 1024 * 1024 + 1, 'a'),
      );
      expect(res.status).toBe(413);
      expect(seen).toHaveLength(0);
    });

    it('lets the owner set approval_mode on a chat turn', async () => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/chat/stream',
          headers: { authorization: 'Bearer owner-session' },
        },
        JSON.stringify({ approval_mode: 'full_auto' }),
      );
      expect(res.status).toBe(200);
      expect(seen).toHaveLength(1);
    });

    it('names the device in the log for allowed and refused calls, without the query', async () => {
      await start();
      await request(frontPort, {
        method: 'GET',
        path: '/gateway/v1/chat/turns?secret=1',
        headers: device,
      });
      await request(frontPort, {
        method: 'POST',
        path: '/gateway/v1/chat/permission-preset',
        headers: device,
      });
      const lines = (log.mock.calls as unknown[][]).map((call) =>
        String(call[0]),
      );
      expect(lines).toEqual([
        'device "phone" called GET /v1/chat/turns',
        'device "phone" refused POST /v1/chat/permission-preset',
      ]);
    });

    it('does not log the owner or touch the allowlist for the owner session', async () => {
      await start();
      const res = await request(
        frontPort,
        {
          method: 'POST',
          path: '/gateway/v1/chat/approval-mode',
          headers: { authorization: 'Bearer owner-session' },
        },
        '{}',
      );
      expect(res.status).toBe(200);
      expect(log).not.toHaveBeenCalled();
    });

    describe('uploads', () => {
      const upload = (headers: Record<string, string>, body = 'hello') =>
        request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/attachments',
            headers: {
              ...device,
              'content-length': String(body.length),
              ...headers,
            },
          },
          body,
        );

      it('forwards a plain upload with the device id the server set, not one the client sent', async () => {
        await start();
        const res = await upload({
          'x-filename': 'notes.txt',
          'content-type': 'text/plain',
          'x-amadeus-device-id': 'someone-else',
        });
        expect(res.status).toBe(200);
        expect(seen).toHaveLength(1);
        expect(seen[0].headers['x-amadeus-device-id']).toBe('d1');
        expect(seen[0].headers['content-disposition']).toBe(
          "attachment; filename*=UTF-8''notes.txt",
        );
        expect(seen[0].body.toString()).toBe('hello');
      });

      it('marks every device call with its id, and an owner call with none', async () => {
        await start();
        await request(frontPort, {
          method: 'GET',
          path: '/gateway/v1/chat/turns',
          headers: device,
        });
        await request(frontPort, {
          method: 'GET',
          path: '/gateway/v1/chat/turns',
          headers: {
            authorization: 'Bearer owner-session',
            'x-amadeus-device-id': 'forged',
          },
        });
        expect(seen[0].headers['x-amadeus-device-id']).toBe('d1');
        expect(seen[1].headers['x-amadeus-device-id']).toBeUndefined();
      });

      it.each([
        [
          'a name with a path',
          { 'x-filename': '../a.txt', 'content-type': 'text/plain' },
          400,
        ],
        [
          'a name with a backslash',
          { 'x-filename': 'a\\b.txt', 'content-type': 'text/plain' },
          400,
        ],
        ['no name', { 'content-type': 'text/plain' }, 400],
        [
          'a name over 240 bytes',
          {
            'x-filename': `${'a'.repeat(240)}.txt`,
            'content-type': 'text/plain',
          },
          400,
        ],
        [
          'an extension off the list',
          { 'x-filename': 'a.svg', 'content-type': 'image/svg+xml' },
          415,
        ],
        [
          'an html file',
          { 'x-filename': 'a.html', 'content-type': 'text/html' },
          415,
        ],
        [
          'no extension',
          { 'x-filename': 'README', 'content-type': 'text/plain' },
          415,
        ],
        [
          'a type that contradicts the extension',
          { 'x-filename': 'a.png', 'content-type': 'application/pdf' },
          415,
        ],
        [
          'a prototype-like extension',
          { 'x-filename': 'a.constructor', 'content-type': 'text/plain' },
          415,
        ],
      ])(
        'refuses %s before reaching the gateway',
        async (_label, headers, status) => {
          await start();
          const res = await upload(headers);
          expect(res.status).toBe(status);
          expect(seen).toHaveLength(0);
        },
      );

      it('accepts a generic type for a listed extension and a jpeg with parameters', async () => {
        await start();
        expect(
          (
            await upload({
              'x-filename': 'a.JPG',
              'content-type': 'application/octet-stream',
            })
          ).status,
        ).toBe(200);
        expect(
          (
            await upload({
              'x-filename': 'a.jpeg',
              'content-type': 'image/jpeg; charset=binary',
            })
          ).status,
        ).toBe(200);
      });

      it('requires a declared size, and refuses one over 20 MiB before any body is read', async () => {
        const headers = {
          'x-filename': 'a.pdf',
          'content-type': 'application/pdf',
        };
        expect(
          deviceUploadRefusal({ ...headers, 'content-length': '20971520' }),
        ).toBeNull();
        expect(
          deviceUploadRefusal({ ...headers, 'content-length': '20971521' }),
        ).toMatchObject({ status: 413 });
        for (const length of [
          undefined,
          '0',
          '-1',
          '1e3',
          'abc',
          '99999999999',
        ]) {
          const refusal = deviceUploadRefusal({
            ...headers,
            ...(length === undefined ? {} : { 'content-length': length }),
          });
          expect(refusal?.status).toBe(411);
        }
        await start();
        // A bodiless POST declares no size.
        const res = await request(frontPort, {
          method: 'POST',
          path: '/gateway/v1/attachments',
          headers: { ...device, ...headers },
        });
        expect(res.status).toBe(411);
        expect(seen).toHaveLength(0);
      });

      it('lets a device delete or read one attachment by id, and keeps release and the rest closed', async () => {
        await start();
        for (const [method, path] of [
          ['GET', '/gateway/v1/attachments/abc_DEF-123'],
          ['DELETE', '/gateway/v1/attachments/abc_DEF-123'],
        ]) {
          const res = await request(frontPort, {
            method,
            path,
            headers: device,
          });
          expect(res.status).toBe(200);
        }
        expect(seen.map((call) => call.headers['x-amadeus-device-id'])).toEqual(
          ['d1', 'd1'],
        );
        seen.length = 0;
        for (const [method, path] of [
          ['POST', '/gateway/v1/attachments/release'],
          ['GET', '/gateway/v1/attachments/release'],
          ['DELETE', '/gateway/v1/attachments/release'],
          ['DELETE', '/gateway/v1/attachments/'],
          ['GET', '/gateway/v1/attachments/a/b'],
          ['GET', '/gateway/v1/attachments'],
          ['HEAD', '/gateway/v1/attachments/abc'],
          ['PUT', '/gateway/v1/attachments/abc'],
        ]) {
          const res = await request(frontPort, {
            method,
            path,
            headers: device,
          });
          expect(res.status).toBe(403);
        }
        expect(seen).toHaveLength(0);
      });

      it('takes the name from Content-Disposition the way the mobile app sends it, and forwards it re-encoded', async () => {
        await start();
        const res = await upload({
          'content-disposition':
            "attachment; filename*=UTF-8''G%C3%BCnl%C3%BCk%20(1).md",
          'content-type': 'text/x-markdown',
          'x-filename': '',
        });
        expect(res.status).toBe(200);
        expect(seen[0].headers['x-filename']).toBeUndefined();
        const disposition = seen[0].headers['content-disposition'] ?? '';
        expect(disposition).toBe(
          "attachment; filename*=UTF-8''G%C3%BCnl%C3%BCk%20%281%29.md",
        );
      });

      it('rewrites a name sent in X-Filename into the same single form', async () => {
        await start();
        await upload({
          'x-filename': 'notes.txt',
          'content-type': 'text/plain',
        });
        expect(seen[0].headers['x-filename']).toBeUndefined();
        expect(seen[0].headers['content-disposition']).toBe(
          "attachment; filename*=UTF-8''notes.txt",
        );
      });

      it.each([
        ["attachment; filename*=UTF-8''..%2Fa.txt"],
        ["attachment; filename*=UTF-8''a%5Cb.txt"],
        ["attachment; filename*=UTF-8''a%00.txt"],
        ["attachment; filename*=UTF-8''%E0%A4%A.txt"],
        ["attachment; filename*=latin1''a.txt"],
        ['attachment; filename="../a.txt"'],
        ['attachment'],
      ])('refuses a Content-Disposition of %s', async (disposition) => {
        await start();
        const res = await upload({
          'content-disposition': disposition,
          'content-type': 'text/plain',
        });
        expect(res.status).toBe(400);
        expect(seen).toHaveLength(0);
      });

      it('takes any declared type for a text file', async () => {
        await start();
        for (const [name, type] of [
          ['a.csv', 'text/comma-separated-values'],
          ['a.md', 'net.daringfireball.markdown'],
          ['a.json', 'application/json'],
          ['a.txt', ''],
        ]) {
          expect(
            (await upload({ 'x-filename': name, 'content-type': type })).status,
          ).toBe(200);
        }
      });
    });

    it('refuses a vault search that is not a JSON object before it reaches the gateway', async () => {
      await start();
      for (const body of ['nope', '[1]', 'x'.repeat(5 * 1024 * 1024)]) {
        const res = await request(
          frontPort,
          { method: 'POST', path: '/gateway/v1/vault/search', headers: device },
          body,
        );
        expect([403, 413]).toContain(res.status);
      }
      expect(seen).toHaveLength(0);
      const ok = await request(
        frontPort,
        { method: 'POST', path: '/gateway/v1/vault/search', headers: device },
        '{"q":"atlas"}',
      );
      expect(ok.status).toBe(200);
      expect(seen[0].body.toString()).toBe('{"q":"atlas"}');
    });

    describe('automatic resume (VPS-3)', () => {
      const LIMIT = 'turn-ap-00000000000000a1';
      const json = { ...device, 'content-type': 'application/json' };

      it.each([
        ['GET', '/gateway/v1/chat/resumes', undefined],
        [
          'PUT',
          `/gateway/v1/chat/resumes/${LIMIT}`,
          '{"enabled":false,"revision":3}',
        ],
        [
          'PUT',
          '/gateway/v1/chat/resumes/turn-ap-12345',
          '{"enabled":true,"revision":0}',
        ],
        ['DELETE', `/gateway/v1/chat/resumes/${LIMIT}`, undefined],
      ])('lets a device call %s %s', async (method, path, body) => {
        await start();
        const res = await request(
          frontPort,
          { method, path, headers: json },
          body,
        );
        expect(res.status).toBe(200);
        expect(seen).toHaveLength(1);
        expect(seen[0].method).toBe(method);
        expect(seen[0].url).toBe(path.slice('/gateway'.length));
        expect(seen[0].headers['x-amadeus-device-id']).toBe('d1');
        if (body) expect(seen[0].body.toString()).toBe(body);
      });

      it('forwards only the two fields, re-encoded', async () => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'PUT',
            path: `/gateway/v1/chat/resumes/${LIMIT}`,
            headers: json,
          },
          ' { "revision" : 7 , "enabled" : true } \n',
        );
        expect(res.status).toBe(200);
        expect(seen[0].body.toString()).toBe('{"enabled":true,"revision":7}');
      });

      it.each([
        '{"enabled":true,"revision":1,"unattended":true}',
        '{"enabled":true,"revision":1,"unattended":false}',
        '{"enabled":true,"revision":1,"unattended":null}',
        '{"enabled":true,"revision":1,"Unattended":true}',
        '{"enabled":true,"revision":1,"UNATTENDED":true}',
        '{"enabled":true,"revision":1,"\\u0075nattended":true}',
        '{"enabled":true,"unattended":true}',
        '{"unattended":true}',
        '{"enabled":true,"revision":1,"unattended":true,"unattended":false}',
        '{"enabled":true,"revision":1,"enabled":false}',
        '{"enabled":true,"revision":1,"Enabled":false}',
        '{"enabled":true,"Revision":1}',
        '{"enabled":true,"reviſion":1}',
        '{"enabled":true}',
        '{"revision":1}',
        '{"enabled":"true","revision":1}',
        '{"enabled":null,"revision":1}',
        '{"enabled":true,"revision":"1"}',
        '{"enabled":true,"revision":-1}',
        '{"enabled":true,"revision":1.5}',
        '{"enabled":true,"revision":1,"extra":1}',
        '{"enabled":true,"revision":1,"nested":{"unattended":true}}',
        '[{"enabled":true,"revision":1}]',
        '{"enabled":true,"revision":1}{"unattended":true}',
        'nope',
        '',
        `{"enabled":true,"revision":1}${' '.repeat(5000)}`,
      ])('refuses the device resume change %s', async (body) => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'PUT',
            path: `/gateway/v1/chat/resumes/${LIMIT}`,
            headers: json,
          },
          body,
        );
        expect([403, 413]).toContain(res.status);
        expect(seen).toHaveLength(0);
      });

      it.each([
        ['PUT', '/gateway/v1/chat/resumes/abc'],
        ['PUT', '/gateway/v1/chat/resumes/turn-ap-XYZ'],
        ['PUT', '/gateway/v1/chat/resumes/turn-ap-00000000000000A1'],
        ['PUT', '/gateway/v1/chat/resumes/turn-ap-'],
        ['PUT', '/gateway/v1/chat/resumes/'],
        ['PUT', '/gateway/v1/chat/resumes'],
        ['PUT', `/gateway/v1/chat/resumes/${LIMIT}/extra`],
        ['PUT', '/gateway/v1/chat/resumes/turn-ap-123456789012345678901'],
        ['DELETE', '/gateway/v1/chat/resumes'],
        ['DELETE', '/gateway/v1/chat/resumes/x'],
        ['POST', '/gateway/v1/chat/resumes'],
        ['POST', `/gateway/v1/chat/resumes/${LIMIT}`],
        ['PATCH', `/gateway/v1/chat/resumes/${LIMIT}`],
        ['GET', `/gateway/v1/chat/resumes/${LIMIT}`],
        ['GET', '/gateway/v1/chat/resumes/'],
        ['GET', '/gateway/v1/chat/conversations/chat-1/items'],
        ['GET', '/gateway/v1/chat/conversations'],
      ])('refuses %s %s for a device', async (method, path) => {
        await start();
        const res = await request(
          frontPort,
          { method, path, headers: json },
          '{"enabled":true,"revision":1}',
        );
        expect([400, 403]).toContain(res.status);
        expect(seen).toHaveLength(0);
      });

      it('refuses a device cancel that carries a body', async () => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'DELETE',
            path: `/gateway/v1/chat/resumes/${LIMIT}`,
            headers: { ...json, 'content-length': 19 },
          },
          '{"unattended":true}',
        );
        expect(res.status).toBe(403);
        expect(seen).toHaveLength(0);
      });

      it('leaves the owner session as it was: any body reaches the gateway', async () => {
        await start();
        const owner = {
          authorization: 'Bearer owner-session',
          'content-type': 'application/json',
        };
        const body = '{"enabled":true,"unattended":true,"revision":2}';
        const res = await request(
          frontPort,
          {
            method: 'PUT',
            path: `/gateway/v1/chat/resumes/${LIMIT}`,
            headers: owner,
          },
          body,
        );
        expect(res.status).toBe(200);
        expect(seen[0].body.toString()).toBe(body);
        expect(seen[0].headers['x-amadeus-device-id']).toBeUndefined();
        const turn = JSON.stringify({
          prompt: 'hi',
          approval_mode: 'full_auto',
          conversation_id: 'anything',
          client_message_id: 'resume:turn-ap-1',
          auto_resume: 'yes',
        });
        const sent = await request(
          frontPort,
          { method: 'POST', path: '/gateway/v1/chat/stream', headers: owner },
          turn,
        );
        expect(sent.status).toBe(200);
        expect(seen[1].body.toString()).toBe(turn);
      });

      it('forwards a device turn with the resume fields unchanged', async () => {
        await start();
        for (const extra of [
          { auto_resume: true },
          { auto_resume: false },
          { conversation_id: 'chat-7', client_message_id: 'mq1x-2-abc123' },
          {
            conversation_id: 'chat-123456',
            client_message_id: '9d5f3c1e-1b2a-4c3d-8e9f-0a1b2c3d4e5f',
            auto_resume: true,
          },
          { client_message_id: 'a' },
        ]) {
          seen = [];
          const body = JSON.stringify({
            prompt: 'hi',
            approval_mode: 'ask',
            ...extra,
          });
          const res = await request(
            frontPort,
            { method: 'POST', path: '/gateway/v1/chat/stream', headers: json },
            body,
          );
          expect(res.status).toBe(200);
          expect(seen[0].body.toString('utf8')).toBe(body);
        }
      });

      it.each([
        { auto_resume: 'true' },
        { auto_resume: 1 },
        { auto_resume: null },
        { auto_resume: {} },
        { conversation_id: 'chat-0' },
        { conversation_id: 'chat-01' },
        { conversation_id: 'chat-' },
        { conversation_id: 'x' },
        { conversation_id: 'chat-1/../2' },
        { conversation_id: 7 },
        { conversation_id: null },
        { conversation_id: 'chat-12345678901234567' },
        { client_message_id: 'resume:turn-ap-00000000000000a1' },
        { client_message_id: 'RESUME:x' },
        { client_message_id: '-bad' },
        { client_message_id: '' },
        { client_message_id: 'a b' },
        { client_message_id: 'x'.repeat(129) },
        { client_message_id: 5 },
        { client_message_id: null },
        { Auto_Resume: true },
        { CONVERSATION_ID: 'chat-1' },
        { Client_Message_Id: 'a1' },
        { conversation_ıd: 'chat-1' },
      ])('refuses a device turn with %j', async (extra) => {
        await start();
        const res = await request(
          frontPort,
          { method: 'POST', path: '/gateway/v1/chat/stream', headers: json },
          JSON.stringify({ prompt: 'hi', ...extra }),
        );
        expect(res.status).toBe(403);
        expect(seen).toHaveLength(0);
      });

      it('refuses a device turn whose conversation_id names no chat on this server', async () => {
        const turn = (conversation: string) =>
          JSON.stringify({
            prompt: 'hi',
            conversation_id: conversation,
            client_message_id: 'mq1x-2-abc123',
          });
        const send = (conversation: string) =>
          request(
            frontPort,
            { method: 'POST', path: '/gateway/v1/chat/stream', headers: json },
            turn(conversation),
          );
        await start();
        for (const conversation of [
          'chat-8',
          'chat-1',
          'chat-9999999999999999',
        ]) {
          const res = await send(conversation);
          expect(res.status).toBe(403);
          expect(
            (JSON.parse(res.body.toString()) as { message: string }).message,
          ).toBe('conversation_id does not name a chat on this server');
        }
        expect(seen).toHaveLength(0);

        // A chat removed meanwhile has no row any more.
        chatRows.delete(7);
        try {
          expect((await send('chat-7')).status).toBe(403);
        } finally {
          chatRows.add(7);
        }
        expect((await send('chat-7')).status).toBe(200);
        expect(seen).toHaveLength(1);
      });

      it('refuses a device turn with a conversation_id when the chat rows cannot be read', async () => {
        const body = JSON.stringify({
          prompt: 'hi',
          conversation_id: 'chat-7',
        });
        const send = () =>
          request(
            frontPort,
            { method: 'POST', path: '/gateway/v1/chat/stream', headers: json },
            body,
          );
        await start(undefined, {
          chatSessionExists: () => {
            throw new Error('SQLITE_BUSY');
          },
        });
        expect((await send()).status).toBe(403);
        await close(front);
        await start({ AMADEUS_GATEWAY_PROXY: 'on' }, null);
        expect((await send()).status).toBe(403);
        // A turn with no conversation_id needs no lookup.
        const plain = await request(
          frontPort,
          { method: 'POST', path: '/gateway/v1/chat/stream', headers: json },
          '{"prompt":"hi"}',
        );
        expect(plain.status).toBe(200);
        expect(seen).toHaveLength(1);
        expect(seen[0].body.toString()).toBe('{"prompt":"hi"}');
      });

      it('lets the owner name any conversation, with or without the chat rows', async () => {
        await start({ AMADEUS_GATEWAY_PROXY: 'on' }, null);
        const body = JSON.stringify({
          prompt: 'hi',
          conversation_id: 'chat-8',
        });
        const res = await request(
          frontPort,
          {
            method: 'POST',
            path: '/gateway/v1/chat/stream',
            headers: {
              authorization: 'Bearer owner-session',
              'content-type': 'application/json',
            },
          },
          body,
        );
        expect(res.status).toBe(200);
        expect(seen[0].body.toString()).toBe(body);
      });

      it('refuses a device resume list that carries a body', async () => {
        await start();
        const res = await request(
          frontPort,
          {
            method: 'GET',
            path: '/gateway/v1/chat/resumes',
            headers: { ...json, 'content-length': 2 },
          },
          '{}',
        );
        expect(res.status).toBe(403);
        expect(
          (JSON.parse(res.body.toString()) as { message: string }).message,
        ).toBe('listing automatic resumes takes no body');
        expect(seen).toHaveLength(0);
      });

      it('reads the top-level keys as written', () => {
        expect(
          topLevelKeys(
            '{"a":1,"b":{"c":2,"a":[3,{"d":4}]},"a":"x\\"y","\\u0062":true}',
          ),
        ).toEqual(['a', 'b', 'a', 'b']);
        expect(topLevelKeys('{}')).toEqual([]);
        expect(topLevelKeys('[]')).toBeNull();
        expect(
          deviceResumeUpdateBody(
            Buffer.from('{"enabled":false,"revision":0}'),
          )?.toString(),
        ).toBe('{"enabled":false,"revision":0}');
        expect(
          deviceStreamBody(Buffer.from('{"prompt":"x"}'))?.toString(),
        ).toBe('{"prompt":"x"}');
      });
    });

    it('matches on method and path only', () => {
      expect(deviceMayCall('POST', '/v1/chat/stream?x=/approval-mode')).toBe(
        true,
      );
      expect(deviceMayCall('post', '/v1/chat/stream')).toBe(false);
      expect(deviceMayCall('GET', '/v1/chat/turns/')).toBe(false);
      expect(deviceMayCall('GET', '/v1/models?brand=codex')).toBe(true);
      expect(deviceMayCall('GET', '/v1/rooms')).toBe(true);
      expect(deviceMayCall('GET', '/v1/rooms/r1/messages?limit=5')).toBe(true);
      expect(deviceMayCall('POST', '/v1/rooms')).toBe(false);
      expect(deviceMayCall('POST', '/v1/rooms/r1/messages')).toBe(false);
      expect(deviceMayCall('GET', '/v1/rooms/r1/agents/x/messages')).toBe(
        false,
      );
      expect(deviceMayCall('HEAD', '/v1/models')).toBe(false);
      expect(deviceMayCall('GET', '/v1/meta')).toBe(true);
      expect(deviceMayCall('POST', '/v1/meta')).toBe(false);
      expect(deviceMayCall('GET', '/v1/chat/resumes?x=1')).toBe(true);
      expect(deviceMayCall('PUT', '/v1/chat/resumes/turn-ap-1')).toBe(true);
      expect(deviceMayCall('PUT', '/v1/chat/resumes/turn-ap-1/x')).toBe(false);
      expect(deviceMayCall('put', '/v1/chat/resumes/turn-ap-1')).toBe(false);
    });
  });

  it.each([
    '/gateway/../v1/rooms',
    '/gateway/v1/%2e%2e/admin',
    '/gateway/v1/%2E%2E/admin',
    '/gateway/v1%2f..%2fadmin',
    '/gateway//evil.example/x',
    '/gateway/v1/%zz',
    '/gateway/v1/a%5cb',
  ])('refuses the path %s', async (path) => {
    await start();
    const res = await request(frontPort, {
      method: 'GET',
      path,
      headers: { authorization: 'Bearer owner-session' },
    });
    expect(res.status).toBe(400);
    expect(seen).toHaveLength(0);
  });

  it('leaves other routes, look-alike prefixes and a disabled proxy to the app', async () => {
    await start();
    for (const path of ['/chat/sessions', '/gatewayx/v1', '/Gateway/v1']) {
      const res = await request(frontPort, {
        method: 'GET',
        path,
        headers: { authorization: 'Bearer owner-session' },
      });
      expect(res.body.toString()).toBe('{"reached":"nest"}');
    }
    await close(front);
    await start({});
    const off = await request(frontPort, {
      method: 'GET',
      path: '/gateway/v1/rooms',
      headers: { authorization: 'Bearer owner-session' },
    });
    expect(off.body.toString()).toBe('{"reached":"nest"}');
    expect(seen).toHaveLength(0);
  });

  it('streams a live response without waiting for it to finish', async () => {
    await start();
    let finish!: () => void;
    onGateway = (_req, res) => {
      res.setHeader('content-type', 'application/x-ndjson');
      res.write('{"type":"first"}\n');
      finish = () => res.end('{"type":"last"}\n');
    };
    const first = await new Promise<string>((resolve, reject) => {
      const call = http.request(
        {
          host: '127.0.0.1',
          port: frontPort,
          method: 'POST',
          path: '/gateway/v1/chat/stream',
          headers: { authorization: 'Bearer owner-session' },
        },
        (res) => {
          expect(res.headers['x-accel-buffering']).toBe('no');
          res.once('data', (chunk: Buffer) => {
            resolve(chunk.toString());
            finish();
          });
        },
      );
      call.on('error', reject);
      call.end('{}');
    });
    expect(first).toBe('{"type":"first"}\n');
  });

  it('relays the gateway status and body of an error answer', async () => {
    await start();
    onGateway = (_req, res) => {
      res.statusCode = 409;
      res.end('{"error":"busy"}');
    };
    const res = await request(
      frontPort,
      {
        method: 'POST',
        path: '/gateway/v1/chat/stream',
        headers: { authorization: 'Bearer owner-session' },
      },
      '{}',
    );
    expect(res.status).toBe(409);
    expect(res.body.toString()).toBe('{"error":"busy"}');
  });

  it('does not follow or expose a gateway redirect', async () => {
    await start();
    onGateway = (_req, res) => {
      res.statusCode = 302;
      res.setHeader('location', 'http://internal.example/x');
      res.end();
    };
    const res = await request(frontPort, {
      method: 'GET',
      path: '/gateway/v1/rooms',
      headers: { authorization: 'Bearer owner-session' },
    });
    expect(res.status).toBe(502);
    expect(res.headers.location).toBeUndefined();
  });

  it("does not relay the gateway's own 401 as a session failure", async () => {
    await start();
    onGateway = (_req, res) => {
      res.statusCode = 401;
      res.end('{"error":"unauthorized"}');
    };
    const res = await request(frontPort, {
      method: 'GET',
      path: '/gateway/v1/rooms',
      headers: { authorization: 'Bearer owner-session' },
    });
    expect(res.status).toBe(502);
    const answer = JSON.parse(res.body.toString()) as { code: string };
    expect(answer.code).toBe('gateway_rejected_credentials');
  });

  it('reaches a gateway given as an IPv6 literal', async () => {
    await start();
    const v6 = http.createServer((_req, res) => res.end('{"v6":true}'));
    const port = await new Promise<number | null>((resolve) => {
      v6.once('error', () => resolve(null));
      v6.listen(0, '::1', () => resolve((v6.address() as AddressInfo).port));
    });
    if (port === null) return; // no IPv6 loopback on this machine
    try {
      process.env.AMADEUS_GATEWAY_URL = `http://[::1]:${port}`;
      const res = await request(frontPort, {
        method: 'GET',
        path: '/gateway/v1/rooms',
        headers: { authorization: 'Bearer owner-session' },
      });
      expect(res.body.toString()).toBe('{"v6":true}');
    } finally {
      await close(v6);
    }
  });

  it('answers 502 when the gateway is down', async () => {
    await start();
    process.env.AMADEUS_GATEWAY_URL = 'http://127.0.0.1:1';
    const res = await request(frontPort, {
      method: 'GET',
      path: '/gateway/v1/rooms',
      headers: { authorization: 'Bearer owner-session' },
    });
    expect(res.status).toBe(502);
    const answer = JSON.parse(res.body.toString()) as { code: string };
    expect(answer.code).toBe('gateway_unreachable');
  });

  it('ends the gateway request when the client disconnects', async () => {
    await start();
    let gatewayClosed!: () => void;
    const closed = new Promise<void>((resolve) => (gatewayClosed = resolve));
    onGateway = (req, res) => {
      res.setHeader('content-type', 'application/x-ndjson');
      res.write('{"type":"first"}\n');
      res.on('close', gatewayClosed);
    };
    await new Promise<void>((resolve) => {
      const call = http.request(
        {
          host: '127.0.0.1',
          port: frontPort,
          method: 'POST',
          path: '/gateway/v1/chat/stream',
          headers: { authorization: 'Bearer owner-session' },
        },
        (res) => {
          res.once('data', () => {
            call.destroy();
            resolve();
          });
        },
      );
      call.on('error', () => {});
      call.end('{}');
    });
    await closed;
  });
});
