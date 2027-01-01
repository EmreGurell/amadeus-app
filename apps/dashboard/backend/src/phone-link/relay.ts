import type { IncomingMessage, Server } from 'node:http';
import type { Duplex } from 'node:stream';
import { Logger } from '@nestjs/common';
import WebSocket, { WebSocketServer } from 'ws';
import { MAX_NOISE_MESSAGE } from './noise';
import { RelayOp } from './frames';

// The server's part of the phone link: it hands bytes from a phone to the
// owner's computer and back. Both call in, so the computer opens no port. What
// it carries is encrypted between the two (noise.ts); this side holds no key
// and can only see who is connected, when, and how much. It decides nothing
// about what a phone may do; the computer does.
//
//   GET /link/host          the computer (a paired device of platform "desktop")
//   GET /link/phone/<id>    a phone, to the computer with that device id

export interface LinkDevice {
  id: string;
  platform: string;
}

export interface RelayOptions {
  authenticate: (token: string) => LinkDevice | undefined;
  hostAllowed: (host: unknown) => boolean;
  /** How often a socket is pinged and its token checked again. */
  pingMs?: number;
}

/** Close codes a client can tell apart. */
export const LinkClose = {
  Revoked: 4401,
  HostOffline: 4404,
  Replaced: 4409,
  Busy: 4429,
} as const;

const HOST_PATH = '/link/host';
const PHONE_PATH = /^\/link\/phone\/([0-9a-f]{8,64})$/;
const MAX_PHONES = 16;
// A phone uses one line, two while it pairs again; what is left over is its dead
// ones, and one phone cannot take the others' places.
const MAX_LINES_OF_ONE = 3;
const PHONES = new Set(['ios', 'android']);
const MAX_BUFFERED = 16 * 1024 * 1024;
const PING_MS = 30_000;

interface Host {
  socket: WebSocket;
  phones: Map<number, WebSocket>;
  nextChannel: number;
}

function bearer(req: IncomingMessage): string | null {
  const header = req.headers.authorization;
  return header?.startsWith('Bearer ') ? header.slice(7) : null;
}

function refuse(socket: Duplex, status: string) {
  socket.end(
    `HTTP/1.1 ${status}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n`,
  );
}

function outer(op: number, channel: number, body: Buffer = Buffer.alloc(0)) {
  const head = Buffer.alloc(5);
  head.writeUInt8(op, 0);
  head.writeUInt32BE(channel, 1);
  return Buffer.concat([head, body]);
}

export function attachRelay(
  server: Server,
  options: RelayOptions,
): { close(): void } {
  const logger = new Logger('PhoneLinkRelay');
  const sockets = new WebSocketServer({
    noServer: true,
    maxPayload: MAX_NOISE_MESSAGE + 5,
    perMessageDeflate: false,
  });
  const hosts = new Map<string, Host>();
  const owners = new WeakMap<WebSocket, string>();

  // A dead connection is noticed, and a revoked device is cut off, within two
  // rounds.
  const guard = (socket: WebSocket, token: string, device: LinkDevice) => {
    let alive = true;
    socket.on('pong', () => (alive = true));
    const timer = setInterval(() => {
      if (!alive) return socket.terminate();
      if (options.authenticate(token)?.id !== device.id) {
        return socket.close(LinkClose.Revoked, 'revoked');
      }
      alive = false;
      socket.ping();
    }, options.pingMs ?? PING_MS);
    timer.unref();
    socket.on('close', () => clearInterval(timer));
    socket.on('error', () => socket.terminate());
  };

  // A reader that does not keep up is dropped, not buffered without end.
  const pass = (to: WebSocket, data: Buffer) => {
    if (to.readyState !== WebSocket.OPEN) return;
    if (to.bufferedAmount > MAX_BUFFERED) to.terminate();
    else to.send(data);
  };

  const acceptHost = (socket: WebSocket, id: string) => {
    const host: Host = { socket, phones: new Map(), nextChannel: 1 };
    hosts.get(id)?.socket.close(LinkClose.Replaced, 'replaced');
    hosts.set(id, host);
    logger.log(`computer ${id} connected`);
    socket.on('message', (raw) => {
      const data = raw as Buffer;
      if (data.length < 5) return;
      const phone = host.phones.get(data.readUInt32BE(1));
      if (!phone) return;
      const op = data.readUInt8(0);
      if (op === RelayOp.Data) pass(phone, data.subarray(5));
      else if (op === RelayOp.Close) phone.close(1000);
    });
    socket.on('close', () => {
      if (hosts.get(id) === host) hosts.delete(id);
      for (const phone of host.phones.values()) {
        phone.close(LinkClose.HostOffline, 'offline');
      }
      logger.log(`computer ${id} disconnected`);
    });
  };

  const acceptPhone = (socket: WebSocket, hostId: string, device: string) => {
    const host = hosts.get(hostId);
    if (!host) return socket.close(LinkClose.HostOffline, 'offline');
    const own = [...host.phones].filter(
      ([, line]) => owners.get(line) === device,
    );
    if (own.length >= MAX_LINES_OF_ONE) {
      const [oldest, line] = own[0];
      host.phones.delete(oldest);
      pass(host.socket, outer(RelayOp.Close, oldest));
      line.terminate();
    }
    if (host.phones.size >= MAX_PHONES) {
      return socket.close(LinkClose.Busy, 'busy');
    }
    const channel = host.nextChannel;
    host.nextChannel = channel === 0xffffffff ? 1 : channel + 1;
    owners.set(socket, device);
    host.phones.set(channel, socket);
    pass(host.socket, outer(RelayOp.Open, channel));
    socket.on('message', (raw) =>
      pass(host.socket, outer(RelayOp.Data, channel, raw as Buffer)),
    );
    socket.on('close', () => {
      host.phones.delete(channel);
      pass(host.socket, outer(RelayOp.Close, channel));
    });
  };

  const onUpgrade = (req: IncomingMessage, socket: Duplex, head: Buffer) => {
    socket.on('error', () => socket.destroy());
    const path = (req.url ?? '').split('?', 1)[0];
    const phoneOf = PHONE_PATH.exec(path)?.[1];
    if (path !== HOST_PATH && !phoneOf) return refuse(socket, '404 Not Found');
    if (!options.hostAllowed(req.headers.host)) {
      return refuse(socket, '400 Bad Request');
    }
    const token = bearer(req);
    const device = token ? options.authenticate(token) : undefined;
    if (!token || !device) return refuse(socket, '401 Unauthorized');
    if (
      phoneOf ? !PHONES.has(device.platform) : device.platform !== 'desktop'
    ) {
      return refuse(socket, '403 Forbidden');
    }
    sockets.handleUpgrade(req, socket, head, (client) => {
      guard(client, token, device);
      if (phoneOf) acceptPhone(client, phoneOf, device.id);
      else acceptHost(client, device.id);
    });
  };
  server.on('upgrade', onUpgrade);
  return {
    close() {
      server.off('upgrade', onUpgrade);
      for (const client of sockets.clients) client.terminate();
      sockets.close();
    },
  };
}
