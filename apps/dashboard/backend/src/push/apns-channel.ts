import {
  BadRequestException,
  ConflictException,
  HttpException,
  HttpStatus,
  Inject,
  Injectable,
  Logger,
  OnModuleDestroy,
  Optional,
} from '@nestjs/common';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { DevicesService } from '../devices/devices.service';
import {
  APPLE_ID,
  ApnsSender,
  DEFAULT_TOPIC,
  TOPIC,
  isApnsKeyPem,
  loadApnsConfig,
  type ApnsConfig,
  type ApnsOutcome,
} from './apns-sender';
import {
  readSecretFile,
  removeSecretFile,
  writeSecretFile,
} from './secret-file';
import type {
  PushNotification,
  PushSendMeta,
  PushSendResult,
  PushSender,
  PushTarget,
} from './push.types';

// H7.3b-2: the Apple (APNs) channel as the person sees it. The key can come
// from the server environment (AMADEUS_APNS_*, which wins) or from the UI
// (a 0600 file next to the Telegram one). The key text, key id, team id and
// device tokens never appear in a status, a log line, an error or a result.

export const APNS_OPTIONS = 'AMADEUS_APNS_OPTIONS';

export interface ApnsLikeSender {
  send(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<PushSendResult>;
  probe(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<ApnsOutcome>;
  close(): void;
}

export interface ApnsChannelOptions {
  dir?: string;
  env?: NodeJS.ProcessEnv;
  now?: () => number;
  createSender?: (config: ApnsConfig) => ApnsLikeSender;
}

export type ApnsStatus =
  | { configured: false; source: null; devices: number }
  | {
      configured: true;
      source: 'settings' | 'env';
      devices: number;
      broken?: true;
      reason?: string;
    };

export interface ApnsTestResult {
  ok: boolean;
  sent?: number;
  reason?: string;
}

const FILE_NAME = 'apns.json';
const KEY_MAX_CHARS = 4096;
const BROKEN_AFTER = 5;
const TEST_LIMIT = 5;
const HOUR_MS = 60 * 60_000;
const TEST_NOTIFICATION: PushNotification = {
  title: 'Amadeus: deneme bildirimi',
  body: 'Bildirimler bu telefonda çalışıyor',
  // No href: the app just opens. Fixed text only, like every notification.
  data: { kind: 'agent_notice' },
};
const KEY_REJECTED =
  'Apple anahtarı reddetti; anahtarı, Anahtar kimliğini ve Ekip kimliğini kontrol et.';

@Injectable()
export class ApnsChannel implements PushSender, OnModuleDestroy {
  private readonly logger = new Logger(ApnsChannel.name);
  private readonly dir: string;
  private readonly env: NodeJS.ProcessEnv;
  private readonly now: () => number;
  private readonly createSender: (config: ApnsConfig) => ApnsLikeSender;
  private readonly listeners = new Set<() => void>();
  private readonly envSender: ApnsLikeSender | null = null;
  private readonly envProblem: string | null = null;
  private readonly fromEnv: boolean;
  private settingsSender: ApnsLikeSender | null = null;
  private loaded = false;
  private keyRejections = 0;
  private broken?: string;
  private testTimes: number[] = [];

  constructor(
    private readonly devices: DevicesService,
    @Optional() @Inject(APNS_OPTIONS) options?: ApnsChannelOptions,
  ) {
    this.env = options?.env ?? process.env;
    this.dir =
      options?.dir ??
      (process.env.AMADEUS_SECRETS_DIR ||
        join(homedir(), '.amadeus', 'secrets'));
    this.now = options?.now ?? Date.now;
    this.createSender =
      options?.createSender ?? ((config) => new ApnsSender(config));
    const loaded = loadApnsConfig(this.env);
    this.fromEnv = loaded.kind !== 'off';
    if (loaded.kind === 'invalid') {
      this.logger.warn(loaded.warning);
      this.envProblem =
        'Sunucu ayarındaki Apple bilgileri eksik ya da geçersiz; sunucu ayarını düzelt.';
    } else if (loaded.kind === 'ok') {
      for (const warning of loaded.warnings) this.logger.warn(warning);
      this.envSender = this.createSender(loaded.config);
    }
  }

  onModuleDestroy(): void {
    this.envSender?.close();
    this.settingsSender?.close();
  }

  get source(): 'settings' | 'env' | null {
    if (this.fromEnv) return 'env';
    return this.activeSettings() ? 'settings' : null;
  }

  // Can deliver right now (a key is set up and Apple has not been refusing it).
  get configured(): boolean {
    return this.active() !== null && this.broken === undefined;
  }

  // Set up from the UI: approvals and notices then default to on (like
  // Telegram). The environment path keeps asking for its explicit switch.
  get fromSettings(): boolean {
    return !this.fromEnv && this.activeSettings() !== null;
  }

  status(): ApnsStatus {
    const devices = this.devices.pushTargets().length;
    if (this.fromEnv) {
      const problem = this.envProblem ?? this.broken;
      return problem === undefined || problem === null
        ? { configured: true, source: 'env', devices }
        : {
            configured: true,
            source: 'env',
            devices,
            broken: true,
            reason: problem,
          };
    }
    if (!this.activeSettings()) {
      return { configured: false, source: null, devices };
    }
    return this.broken === undefined
      ? { configured: true, source: 'settings', devices }
      : {
          configured: true,
          source: 'settings',
          devices,
          broken: true,
          reason: this.broken,
        };
  }

  onChange(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  configure(body: unknown): ApnsStatus {
    this.refuseWhenEnv();
    const { keyPem, keyId, teamId } = this.parse(body);
    // Built before anything is written, so a key Node cannot use leaves the
    // old setup untouched.
    const sender = this.createSender(this.configFor(keyPem, keyId, teamId));
    try {
      writeSecretFile(
        this.dir,
        FILE_NAME,
        JSON.stringify({ key_p8: keyPem, key_id: keyId, team_id: teamId }),
      );
    } catch (error) {
      sender.close();
      throw error;
    }
    this.settingsSender?.close();
    this.settingsSender = sender;
    this.loaded = true;
    this.keyRejections = 0;
    this.broken = undefined;
    this.emit();
    return this.status();
  }

  clear(): void {
    this.refuseWhenEnv();
    removeSecretFile(this.dir, FILE_NAME);
    this.settingsSender?.close();
    this.settingsSender = null;
    this.loaded = true;
    this.keyRejections = 0;
    this.broken = undefined;
    this.emit();
  }

  async send(
    target: PushTarget,
    notification: PushNotification,
    meta?: PushSendMeta,
  ): Promise<PushSendResult> {
    const sender = this.active();
    if (!sender) return 'failed';
    const outcome = await sender.probe(target, notification, meta);
    this.record([outcome]);
    return outcome.result;
  }

  // Not gated on `broken`: a test that gets through revives a refused key.
  // Gated on a per-hour budget instead.
  async test(): Promise<ApnsTestResult> {
    const sender = this.active();
    if (!sender) {
      return {
        ok: false,
        reason: this.envProblem ?? 'Apple bildirimi yapılandırılmadı.',
      };
    }
    const targets = this.devices.pushTargets();
    if (targets.length === 0) {
      return {
        ok: false,
        reason:
          'Kayıtlı telefon yok. Telefonda Amadeus uygulamasını aç ve bildirim iznini ver.',
      };
    }
    const now = this.now();
    this.testTimes = this.testTimes.filter((at) => now - at < HOUR_MS);
    if (this.testTimes.length >= TEST_LIMIT) {
      throw new HttpException(
        'Saatte en çok 5 deneme yapılabilir; sonra yeniden dene.',
        HttpStatus.TOO_MANY_REQUESTS,
      );
    }
    this.testTimes.push(now);
    const outcomes: ApnsOutcome[] = [];
    for (const target of targets) {
      if (!this.devices.isPushTargetCurrent(target)) continue;
      let outcome: ApnsOutcome;
      try {
        outcome = await sender.probe(target, TEST_NOTIFICATION);
      } catch {
        outcome = { result: 'failed', keyRejected: false };
      }
      if (outcome.result === 'invalid_token') this.devices.dropPushToken(target);
      outcomes.push(outcome);
    }
    this.record(outcomes);
    const sent = outcomes.filter((o) => o.result === 'sent').length;
    if (sent > 0) return { ok: true, sent };
    if (outcomes.some((o) => o.keyRejected)) {
      return { ok: false, reason: KEY_REJECTED };
    }
    if (outcomes.length > 0 && outcomes.every((o) => o.result === 'invalid_token')) {
      return {
        ok: false,
        reason:
          'Telefonun bildirim kaydı geçersiz. Telefonda Amadeus uygulamasını yeniden aç.',
      };
    }
    return {
      ok: false,
      reason: "Apple'a ulaşılamadı (ağ ya da zaman aşımı); sonra yeniden dene.",
    };
  }

  private active(): ApnsLikeSender | null {
    return this.fromEnv ? this.envSender : this.activeSettings();
  }

  private refuseWhenEnv(): void {
    if (this.fromEnv) {
      throw new ConflictException(
        'Apple bildirim anahtarı sunucu ayarından kurulmuş; buradan değiştirilemez.',
      );
    }
  }

  // A key that Apple refuses five times in a row (a wrong key / id) stops the
  // sends until a test or a new setup works. A network trouble says nothing
  // about the key: it neither counts nor resets.
  private record(outcomes: ApnsOutcome[]): void {
    if (outcomes.some((o) => o.result === 'sent')) {
      const was = this.broken !== undefined;
      this.keyRejections = 0;
      this.broken = undefined;
      if (was) this.emit();
      return;
    }
    if (!outcomes.some((o) => o.keyRejected)) return;
    this.keyRejections += 1;
    if (this.keyRejections >= BROKEN_AFTER && this.broken === undefined) {
      this.broken = KEY_REJECTED;
      this.logger.warn(
        'Apple kanalı anahtarın art arda 5 kez reddedilmesi üzerine bozuk işaretlendi; ayarlardan yeniden yapılandır.',
      );
      this.emit();
    }
  }

  private parse(body: unknown): {
    keyPem: string;
    keyId: string;
    teamId: string;
  } {
    if (typeof body !== 'object' || body === null || Array.isArray(body)) {
      throw new BadRequestException('Apple ayarı geçersiz.');
    }
    const { key_p8: key, key_id: keyId, team_id: teamId } = body as Record<
      string,
      unknown
    >;
    if (
      typeof key !== 'string' ||
      key.length > KEY_MAX_CHARS ||
      !isApnsKeyPem(key)
    ) {
      throw new BadRequestException(
        'Anahtar dosyası (.p8) geçersiz. Apple’dan indirdiğin .p8 dosyasını seç.',
      );
    }
    if (typeof keyId !== 'string' || !APPLE_ID.test(keyId.trim())) {
      throw new BadRequestException(
        'Anahtar kimliği (Key ID) 10 harf ya da rakam olmalı.',
      );
    }
    if (typeof teamId !== 'string' || !APPLE_ID.test(teamId.trim())) {
      throw new BadRequestException(
        'Ekip kimliği (Team ID) 10 harf ya da rakam olmalı.',
      );
    }
    return { keyPem: key, keyId: keyId.trim(), teamId: teamId.trim() };
  }

  private configFor(
    keyPem: string,
    keyId: string,
    teamId: string,
  ): ApnsConfig {
    const topic = (this.env.AMADEUS_APNS_TOPIC ?? '').trim();
    const rawEnv = (this.env.AMADEUS_APNS_ENV ?? '').trim().toLowerCase();
    return {
      keyPem,
      keyId,
      teamId,
      topic: TOPIC.test(topic) ? topic : DEFAULT_TOPIC,
      environment:
        rawEnv === 'production' || rawEnv === 'sandbox' ? rawEnv : undefined,
    };
  }

  private activeSettings(): ApnsLikeSender | null {
    if (this.loaded) return this.settingsSender;
    this.loaded = true;
    try {
      const text = readSecretFile(this.dir, FILE_NAME, () =>
        this.logger.warn(
          'Apple ayar dosyası güvenli değil (sembolik bağ ya da izinler başkalarına açık); kanal kapalı. Ayarlardan yeniden yapılandır.',
        ),
      );
      if (text === null) return null;
      const raw = JSON.parse(text) as Record<string, unknown>;
      if (
        typeof raw.key_p8 === 'string' &&
        typeof raw.key_id === 'string' &&
        typeof raw.team_id === 'string' &&
        APPLE_ID.test(raw.key_id) &&
        APPLE_ID.test(raw.team_id) &&
        isApnsKeyPem(raw.key_p8)
      ) {
        this.settingsSender = this.createSender(
          this.configFor(raw.key_p8, raw.key_id, raw.team_id),
        );
      }
    } catch {
      this.settingsSender = null;
    }
    return this.settingsSender;
  }

  private emit(): void {
    for (const listener of this.listeners) {
      try {
        listener();
      } catch {
        // A listener must not break the write that triggered it.
      }
    }
  }
}
