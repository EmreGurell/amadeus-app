import {
  gmailApiBase,
  readClient,
  readToken,
  refreshAccessToken,
  scopeAllowsModify,
} from '../gmail-credentials';

// Errors that reach the model are short Turkish texts, never a response body.
export class GmailToolError extends Error {}

export const NOT_CONNECTED = "Gmail bağlı değil: Customize > Connectors'tan bağla";
export const NEEDS_RECONNECT = 'izin yetmiyor: yeniden bağlan';

const REQUEST_TIMEOUT_MS = 20_000;
// Pushing up to ~25 MB of mail takes far longer than a JSON call.
const UPLOAD_TIMEOUT_MS = 180_000;
const MAX_RETRIES = 3;
// A large mailbox can hit Google's per-second quota; waiting it out costs nothing.
const MAX_RATE_RETRIES = 6;
const TOKEN_MARGIN_MS = 60_000;

export type GmailRequestOptions = {
  query?: Record<string, string | number | string[] | undefined>;
  body?: unknown;
  // Sending is not idempotent: a 5xx may have delivered the mail, so only 429 is retried.
  retryServerErrors?: boolean;
};

export class GmailClient {
  private cached: { token: string; expiresAt: number; refresh: string } | null = null;

  constructor(private readonly backoffMs = 400) {}

  requireModify(): void {
    const stored = readToken();
    if (!stored || !readClient()) throw new GmailToolError(NOT_CONNECTED);
    if (!scopeAllowsModify(stored.scope)) throw new GmailToolError(NEEDS_RECONNECT);
  }

  async request(method: 'GET' | 'POST', path: string, options: GmailRequestOptions = {}): Promise<unknown> {
    const url = new URL(`${gmailApiBase()}/gmail/v1/users/me/${path}`);
    for (const [key, value] of Object.entries(options.query ?? {})) {
      if (Array.isArray(value)) for (const item of value) url.searchParams.append(key, item);
      else if (value !== undefined) url.searchParams.set(key, String(value));
    }
    return this.execute(url, method, {
      contentType: options.body !== undefined ? 'application/json' : undefined,
      body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
      retryServer: options.retryServerErrors !== false,
      timeoutMs: REQUEST_TIMEOUT_MS,
    });
  }

  // Sends a finished RFC 822 message as raw bytes through the media upload endpoint (no base64 wrapper, no size
  // blow-up). Never retried on a 5xx or a timeout: the mail may already have gone out.
  async sendRaw(message: Buffer): Promise<unknown> {
    const url = new URL(`${gmailApiBase()}/upload/gmail/v1/users/me/messages/send`);
    url.searchParams.set('uploadType', 'media');
    return this.execute(url, 'POST', {
      contentType: 'message/rfc822',
      // A Buffer is a valid fetch body at runtime; the DOM typings only know ArrayBuffer-backed views.
      body: message as unknown as BodyInit,
      retryServer: false,
      timeoutMs: UPLOAD_TIMEOUT_MS,
    });
  }

  private async execute(
    url: URL,
    method: 'GET' | 'POST',
    send: { contentType?: string; body?: BodyInit; retryServer: boolean; timeoutMs: number },
  ): Promise<unknown> {
    const { retryServer } = send;
    let refreshedAfter401 = false;
    for (let attempt = 0; ; attempt++) {
      const token = await this.accessToken();
      let res: Response | null = null;
      try {
        res = await fetch(url, {
          method,
          headers: {
            Authorization: `Bearer ${token}`,
            ...(send.contentType ? { 'Content-Type': send.contentType } : {}),
          },
          body: send.body,
          signal: AbortSignal.timeout(send.timeoutMs),
        });
      } catch {
        if (!retryServer || attempt >= MAX_RETRIES) throw new GmailToolError('Gmail yanıt vermedi (zaman aşımı)');
        await this.sleep(attempt);
        continue;
      }
      if (res.ok) {
        if (method === 'POST' && res.status === 204) return {};
        try {
          return await res.json();
        } catch (error) {
          // A send answered 2xx has gone out even if its answer cannot be read: it must not look like a plain failure.
          if (!retryServer) return {};
          throw error;
        }
      }
      if (res.status === 401 && !refreshedAfter401) {
        refreshedAfter401 = true;
        this.cached = null;
        continue;
      }
      const rateLimited = res.status === 429 || (await isRateLimit(res));
      const retryable = rateLimited || (retryServer && res.status >= 500);
      if (retryable && attempt < (rateLimited ? MAX_RATE_RETRIES : MAX_RETRIES)) {
        await this.sleep(attempt);
        continue;
      }
      throw new GmailToolError(describeStatus(res.status, retryable));
    }
  }

  private sleep(attempt: number): Promise<void> {
    return new Promise((resolve) => setTimeout(resolve, this.backoffMs * 2 ** attempt));
  }

  private async accessToken(): Promise<string> {
    const client = readClient();
    const stored = readToken();
    if (!client || !stored) throw new GmailToolError(NOT_CONNECTED);
    if (this.cached && this.cached.refresh === stored.refresh_token && Date.now() < this.cached.expiresAt) {
      return this.cached.token;
    }
    for (let attempt = 0; ; attempt++) {
      const result = await refreshAccessToken(client, stored);
      if (result.ok && typeof result.body.access_token === 'string') {
        const seconds = typeof result.body.expires_in === 'number' ? result.body.expires_in : 3600;
        this.cached = {
          token: result.body.access_token,
          expiresAt: Date.now() + seconds * 1000 - TOKEN_MARGIN_MS,
          refresh: stored.refresh_token,
        };
        return this.cached.token;
      }
      if (!result.ok && result.status >= 400 && result.status < 500 && result.status !== 429) {
        throw new GmailToolError('Gmail bağlantısı geçersiz: yeniden bağlan');
      }
      if (attempt >= MAX_RETRIES) throw new GmailToolError('Gmail erişim anahtarı yenilenemedi');
      await this.sleep(attempt);
    }
  }
}

async function isRateLimit(res: Response): Promise<boolean> {
  if (res.status !== 403) return false;
  try {
    const body = (await res.clone().json()) as { error?: { errors?: { reason?: string }[] } };
    return (body.error?.errors ?? []).some((e) => e.reason === 'rateLimitExceeded' || e.reason === 'userRateLimitExceeded');
  } catch {
    return false;
  }
}

function describeStatus(status: number, wasRetried: boolean): string {
  if (status === 401) return 'Gmail bağlantısı geçersiz: yeniden bağlan';
  if (status === 403 && !wasRetried) return NEEDS_RECONNECT;
  if (status === 404) return 'Mail bulunamadı';
  if (status === 400) return 'Gmail isteği geçersiz';
  if (status === 429 || wasRetried) return 'Gmail şu an yoğun, sonra tekrar dene';
  return `Gmail hatası (HTTP ${status})`;
}
