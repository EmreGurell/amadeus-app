import {
  BadGatewayException,
  BadRequestException,
  ConflictException,
  Inject,
  Injectable,
  OnApplicationBootstrap,
  OnApplicationShutdown,
} from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import { hostname } from 'node:os';
import { eq } from 'drizzle-orm';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { phoneLink, phoneLinkPeers } from '../db/schema';
import { DevicesService } from '../devices/devices.service';
import { LinkHost, type Caller, type LinkState } from './host';

const PAIRING_TTL_MS = 10 * 60_000;
const SERVER_TIMEOUT_MS = 20_000;
const DEVICE_ID = /^[0-9a-f]{8,64}$/;

export interface TurnOnInput {
  server_url: string;
  /** A pairing code of the server, which the desktop asks for as its owner. */
  code: string;
}

/** HTTPS, or plain HTTP on this machine (tests); the origin only. */
export function linkServerOrigin(value: unknown): string {
  let url: URL;
  try {
    url = new URL(typeof value === 'string' ? value : '');
  } catch {
    throw new BadRequestException('Sunucu adresi geçersiz');
  }
  const local = ['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname);
  if (
    (url.protocol !== 'https:' && !(url.protocol === 'http:' && local)) ||
    url.username ||
    url.password
  ) {
    throw new BadRequestException('Sunucu adresi HTTPS olmalı');
  }
  return url.origin;
}

@Injectable()
export class PhoneLinkService
  implements OnApplicationBootstrap, OnApplicationShutdown
{
  private host: LinkHost | null = null;
  private stopListening: (() => void) | null = null;
  // One code at a time, in memory only: it is gone when Amadeus restarts.
  private pairing: { id: string; psk: Buffer; endsAt: number } | null = null;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly devices: DevicesService,
  ) {}

  onApplicationBootstrap() {
    this.stopListening = this.devices.onRevoke((id) => {
      const gone = this.db
        .delete(phoneLinkPeers)
        .where(eq(phoneLinkPeers.device_id, id))
        .run();
      if (gone.changes > 0) this.host?.disconnectDevice(id);
    });
    this.connect();
  }

  onApplicationShutdown() {
    this.stopListening?.();
    this.host?.stop();
  }

  private row() {
    return this.db.select().from(phoneLink).where(eq(phoneLink.id, 1)).get();
  }

  enabled(): boolean {
    return this.host !== null;
  }

  status(): {
    enabled: boolean;
    state: LinkState | null;
    server_url: string | null;
    phones: { device_id: string; name: string; last_seen_at: Date | null }[];
  } {
    const row = this.row();
    const known = new Map(this.devices.list().map((d) => [d.id, d]));
    return {
      enabled: this.enabled(),
      state: this.host?.state ?? null,
      server_url: row?.server_url ?? null,
      phones: this.db
        .select({ device_id: phoneLinkPeers.device_id })
        .from(phoneLinkPeers)
        .all()
        .flatMap(({ device_id }) => {
          const device = known.get(device_id);
          return device && !device.revoked_at
            ? [
                {
                  device_id,
                  name: device.name,
                  last_seen_at: device.last_seen_at,
                },
              ]
            : [];
        }),
    };
  }

  private async callServer(url: string, init: RequestInit): Promise<Response> {
    try {
      return await fetch(url, {
        ...init,
        redirect: 'error',
        signal: AbortSignal.timeout(SERVER_TIMEOUT_MS),
      });
    } catch {
      throw new BadGatewayException('Sunucuya ulaşılamadı');
    }
  }

  // Turning on and off wait for each other: both talk to the server halfway.
  private changing: Promise<unknown> = Promise.resolve();
  private inTurn<T>(change: () => Promise<T>): Promise<T> {
    const next = this.changing.then(change, change);
    this.changing = next.catch(() => undefined);
    return next;
  }

  turnOn(input: TurnOnInput) {
    return this.inTurn(() => this.join(input));
  }

  /** Cuts every phone off, here first; then this computer leaves the server. */
  turnOff() {
    return this.inTurn(() => this.leave());
  }

  private async join(input: TurnOnInput) {
    const origin = linkServerOrigin(input?.server_url);
    if (typeof input.code !== 'string' || !input.code) {
      throw new BadRequestException('Eşleştirme kodu gerekli');
    }
    if (this.row())
      throw new ConflictException('Telefon bağlantısı zaten açık');
    const response = await this.callServer(`${origin}/devices/enroll`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify({
        code: input.code,
        name: `${this.computerName()} (telefon bağlantısı)`.slice(0, 80),
        platform: 'desktop',
      }),
    });
    const body = (await response.json().catch(() => null)) as {
      device?: { id?: unknown };
      token?: unknown;
    } | null;
    const hostId = body?.device?.id;
    const token = body?.token;
    if (
      !response.ok ||
      typeof hostId !== 'string' ||
      !DEVICE_ID.test(hostId) ||
      typeof token !== 'string' ||
      !token.startsWith('amd_')
    ) {
      throw new BadGatewayException('Sunucu bu bilgisayarı kabul etmedi');
    }
    this.db
      .insert(phoneLink)
      .values({
        id: 1,
        server_url: origin,
        host_id: hostId,
        server_token: token,
        created_at: new Date(),
      })
      .run();
    this.connect();
    return this.status();
  }

  private async leave() {
    const row = this.row();
    this.host?.stop();
    this.host = null;
    this.pairing = null;
    for (const peer of this.db.select().from(phoneLinkPeers).all()) {
      this.devices.revoke(peer.device_id);
    }
    this.db.delete(phoneLinkPeers).run();
    this.db.delete(phoneLink).run();
    if (row) {
      await this.callServer(`${row.server_url}/devices/${row.host_id}`, {
        method: 'DELETE',
        headers: { authorization: `Bearer ${row.server_token}` },
      }).catch(() => undefined);
    }
    return this.status();
  }

  createPairing(now = Date.now()) {
    const row = this.row();
    if (!row || !this.host) {
      throw new ConflictException('Önce telefon bağlantısını aç');
    }
    const id = `p${randomBytes(8).toString('hex')}`;
    const psk = randomBytes(32);
    this.pairing = { id, psk, endsAt: now + PAIRING_TTL_MS };
    const query = new URLSearchParams({
      v: '1',
      s: row.server_url,
      h: row.host_id,
      i: id,
      k: psk.toString('base64url'),
      n: this.computerName(),
    });
    return {
      // The key itself: shown on this screen, read by the phone's camera,
      // never sent to the server.
      link: `amadeus://mac?${query.toString()}`,
      expires_at: new Date(this.pairing.endsAt),
    };
  }

  private computerName(): string {
    return (
      hostname()
        .replace(/\.local$/i, '')
        .slice(0, 48) || 'Bilgisayar'
    );
  }

  private caller(keyId: string): Caller | undefined {
    const pairing = this.pairing;
    if (pairing?.id === keyId) {
      return Date.now() < pairing.endsAt
        ? { kind: 'pairing', psk: pairing.psk }
        : undefined;
    }
    const peer = this.db
      .select()
      .from(phoneLinkPeers)
      .where(eq(phoneLinkPeers.id, keyId))
      .get();
    return peer
      ? {
          kind: 'phone',
          psk: Buffer.from(peer.psk, 'base64url'),
          deviceId: peer.device_id,
        }
      : undefined;
  }

  private pair(keyId: string, name: string, platform: string) {
    if (platform !== 'ios' && platform !== 'android') {
      throw new BadRequestException('Yalnız telefon eşleştirilebilir');
    }
    if (this.pairing?.id !== keyId || Date.now() >= this.pairing.endsAt) {
      throw new BadRequestException('Kod kullanıldı ya da süresi doldu');
    }
    const { device, token } = this.devices.enroll({
      code: this.devices.createEnrollment().code,
      name,
      platform,
    });
    this.pairing = null; // one phone per code
    const id = `k${randomBytes(8).toString('hex')}`;
    const psk = randomBytes(32).toString('base64url');
    this.db
      .insert(phoneLinkPeers)
      .values({ id, device_id: device.id, psk, created_at: new Date() })
      .run();
    return {
      key_id: id,
      key: psk,
      token,
      device_id: device.id,
      name: this.computerName(),
    };
  }

  private connect() {
    const row = this.row();
    if (!row || this.host) return;
    this.host = new LinkHost({
      relayUrl: `${row.server_url.replace(/^http/, 'ws')}/link/host`,
      hostId: row.host_id,
      token: row.server_token,
      port: () => Number(process.env.PORT ?? 3100),
      caller: (keyId) => this.caller(keyId),
      deviceOfToken: (token) => this.devices.authenticateDeviceToken(token)?.id,
      pair: (keyId, name, platform) => this.pair(keyId, name, platform),
    });
    this.host.start();
  }
}
