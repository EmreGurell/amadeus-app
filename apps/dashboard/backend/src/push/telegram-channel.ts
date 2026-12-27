import {
  BadRequestException,
  HttpException,
  HttpStatus,
  Inject,
  Injectable,
  Logger,
  Optional,
} from '@nestjs/common';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { readSecretFile, removeSecretFile, writeSecretFile } from './secret-file';
import {
  PUSH_FETCH,
  type FetchLike,
  type PushNotification,
  type PushTelegramChannel,
} from './push.types';

// H7.3b-1: the Telegram bot channel. The token and chat id live in a 0600
// file under the secrets directory (same place and mode as the Discord bot
// token and the skill secrets) and never leave this class: not in a status,
// a log line, an error message or a result.

export const TELEGRAM_OPTIONS = 'AMADEUS_TELEGRAM_OPTIONS';

export interface TelegramOptions {
  dir?: string;
  now?: () => number;
  timeoutMs?: number;
}

export type TelegramStatus =
  | { configured: false }
  | { configured: true; chat_label: string }
  | { configured: true; broken: true; reason: string };

export interface TelegramTestResult {
  ok: boolean;
  reason?: string;
}

interface Credentials {
  token: string;
  chatId: string;
}

type Outcome = { ok: true } | { ok: false; permanent: boolean; reason: string };

const FILE_NAME = 'telegram-bot.json';
// The label never derives from the chat id: a fixed word is all the screen
// needs to say "set up".
const CHAT_LABEL = 'Telegram sohbeti';
const TOKEN_FORMAT = /^\d{6,16}:[A-Za-z0-9_-]{30,64}$/;
const CHAT_FORMAT = /^(-?\d{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$/;
// Consecutive permanent failures before the channel stops trying.
const BROKEN_AFTER = 5;
const TEST_LIMIT = 5;
const HOUR_MS = 60 * 60_000;
const TEST_TEXT = 'Amadeus: deneme bildirimi';

@Injectable()
export class TelegramChannel implements PushTelegramChannel {
  private readonly logger = new Logger(TelegramChannel.name);
  private readonly fetchImpl: FetchLike;
  private readonly dir: string;
  private readonly now: () => number;
  private readonly timeoutMs: number;
  private readonly listeners = new Set<() => void>();
  private credentials: Credentials | null = null;
  private loaded = false;
  private permanentFailures = 0;
  private broken?: string;
  private testTimes: number[] = [];

  constructor(
    @Optional() @Inject(PUSH_FETCH) fetchImpl?: FetchLike,
    @Optional() @Inject(TELEGRAM_OPTIONS) options?: TelegramOptions,
  ) {
    this.fetchImpl = fetchImpl ?? ((url, init) => fetch(url, init));
    this.dir =
      options?.dir ??
      (process.env.AMADEUS_SECRETS_DIR ||
        join(homedir(), '.amadeus', 'secrets'));
    this.now = options?.now ?? Date.now;
    this.timeoutMs = options?.timeoutMs ?? 10_000;
  }

  get available(): boolean {
    return this.load() !== null && this.broken === undefined;
  }

  status(): TelegramStatus {
    if (this.load() === null) return { configured: false };
    if (this.broken !== undefined) {
      return { configured: true, broken: true, reason: this.broken };
    }
    return { configured: true, chat_label: CHAT_LABEL };
  }

  onChange(listener: () => void): () => void {
    this.listeners.add(listener);
    return () => {
      this.listeners.delete(listener);
    };
  }

  configure(body: unknown): TelegramStatus {
    const credentials = this.parse(body);
    this.writeSecret(
      JSON.stringify({
        bot_token: credentials.token,
        chat_id: credentials.chatId,
      }),
    );
    this.credentials = credentials;
    this.loaded = true;
    this.permanentFailures = 0;
    this.broken = undefined;
    this.emit();
    return this.status();
  }

  clear(): void {
    removeSecretFile(this.dir, FILE_NAME);
    this.credentials = null;
    this.loaded = true;
    this.permanentFailures = 0;
    this.broken = undefined;
    this.emit();
  }

  async send(notification: PushNotification): Promise<'sent' | 'failed'> {
    if (!this.available) return 'failed';
    const outcome = await this.post(`Amadeus: ${notification.title}`);
    this.record(outcome);
    return outcome.ok ? 'sent' : 'failed';
  }

  // Not gated on `available`: a broken channel is revived by a test that
  // succeeds. Gated on a per-hour budget instead.
  async test(): Promise<TelegramTestResult> {
    if (this.load() === null) {
      return { ok: false, reason: 'Telegram yapılandırılmadı.' };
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
    const wasBroken = this.broken !== undefined;
    const outcome = await this.post(TEST_TEXT);
    this.record(outcome);
    if (outcome.ok) {
      if (wasBroken) this.emit();
      return { ok: true };
    }
    return { ok: false, reason: outcome.reason };
  }

  private writeSecret(content: string): void {
    writeSecretFile(this.dir, FILE_NAME, content);
  }

  private parse(body: unknown): Credentials {
    if (typeof body !== 'object' || body === null || Array.isArray(body)) {
      throw new BadRequestException('Telegram ayarı geçersiz.');
    }
    const { bot_token: token, chat_id: chat } = body as Record<string, unknown>;
    if (typeof token !== 'string' || !TOKEN_FORMAT.test(token.trim())) {
      throw new BadRequestException('Bot token biçimi geçersiz.');
    }
    const chatId =
      typeof chat === 'number' && Number.isSafeInteger(chat)
        ? String(chat)
        : typeof chat === 'string'
          ? chat.trim()
          : '';
    if (!CHAT_FORMAT.test(chatId)) {
      throw new BadRequestException('Sohbet kimliği biçimi geçersiz.');
    }
    return { token: token.trim(), chatId };
  }

  private load(): Credentials | null {
    if (this.loaded) return this.credentials;
    this.loaded = true;
    try {
      const raw = JSON.parse(this.readSecret()) as {
        bot_token?: unknown;
        chat_id?: unknown;
      };
      if (
        typeof raw.bot_token === 'string' &&
        TOKEN_FORMAT.test(raw.bot_token) &&
        typeof raw.chat_id === 'string' &&
        CHAT_FORMAT.test(raw.chat_id)
      ) {
        this.credentials = { token: raw.bot_token, chatId: raw.chat_id };
      }
    } catch {
      this.credentials = null;
    }
    return this.credentials;
  }

  // A link or a file open to others turns the channel off with one warning.
  private readSecret(): string {
    const content = readSecretFile(this.dir, FILE_NAME, () =>
      this.logger.warn(
        'Telegram ayar dosyası güvenli değil (sembolik bağ ya da izinler başkalarına açık); kanal kapalı. Ayarlardan yeniden yapılandır.',
      ),
    );
    if (content === null) throw new Error('missing');
    return content;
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

  private record(outcome: Outcome): void {
    if (outcome.ok) {
      this.permanentFailures = 0;
      this.broken = undefined;
      return;
    }
    // "Consecutive" counts permanent failures only; only a success ends the
    // run. Network, timeout, 429 and 5xx say nothing about the setup: they
    // neither count toward "broken" nor reset the count.
    if (!outcome.permanent) return;
    this.permanentFailures += 1;
    if (this.permanentFailures >= BROKEN_AFTER && this.broken === undefined) {
      this.broken = outcome.reason;
      this.logger.warn(
        'Telegram kanalı art arda 5 kalıcı hatadan sonra bozuk işaretlendi; ayarlardan yeniden yapılandır.',
      );
      this.emit();
    }
  }

  private async post(text: string): Promise<Outcome> {
    const credentials = this.load();
    if (!credentials)
      return {
        ok: false,
        permanent: true,
        reason: 'Telegram yapılandırılmadı.',
      };
    const unreachable: Outcome = {
      ok: false,
      permanent: false,
      reason: "Telegram'a ulaşılamadı (ağ ya da zaman aşımı).",
    };
    const controller = new AbortController();
    let timer: NodeJS.Timeout | undefined;
    try {
      // Raced against a timer as well as aborted: a stuck call must not hold
      // the poller even when the fetch implementation ignores the signal.
      const response = await Promise.race([
        this.fetchImpl(
          `https://api.telegram.org/bot${credentials.token}/sendMessage`,
          {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
              chat_id: credentials.chatId,
              text,
              disable_web_page_preview: true,
            }),
            signal: controller.signal,
            // The host is fixed; a redirect would only carry the token path
            // somewhere else.
            redirect: 'manual',
          },
        ),
        new Promise<never>((_, reject) => {
          timer = setTimeout(() => {
            controller.abort();
            reject(new Error('timeout'));
          }, this.timeoutMs);
          timer.unref();
        }),
      ]);
      const description = await this.description(response);
      return this.classify(response.status, description);
    } catch {
      // The error text can carry the request URL (the token); drop it.
      return unreachable;
    } finally {
      if (timer) clearTimeout(timer);
    }
  }

  private async description(response: Response): Promise<string> {
    try {
      const parsed = (await response.json()) as { description?: unknown };
      return typeof parsed.description === 'string'
        ? parsed.description.toLowerCase()
        : '';
    } catch {
      return '';
    }
  }

  // Reasons are our own sentences; Telegram's description is only matched,
  // never echoed.
  private classify(status: number, description: string): Outcome {
    if (status >= 200 && status < 300) return { ok: true };
    if (status === 401 || status === 404) {
      return { ok: false, permanent: true, reason: 'Bot token geçersiz.' };
    }
    if (status === 403) {
      return {
        ok: false,
        permanent: true,
        reason: 'Bot engellenmiş ya da bu sohbete yazamıyor.',
      };
    }
    if (status === 400) {
      return {
        ok: false,
        permanent: true,
        reason: description.includes('chat not found')
          ? 'Sohbet bulunamadı (kimliği ve botun sohbette olduğunu kontrol et).'
          : 'Telegram isteği reddetti.',
      };
    }
    return {
      ok: false,
      permanent: false,
      reason: 'Telegram şu an yanıt vermiyor; sonra yeniden dene.',
    };
  }
}
