import { BadRequestException, Injectable } from '@nestjs/common';
import { createServer, type Server } from 'node:http';
import { existsSync, unlinkSync } from 'node:fs';
import { randomBytes, timingSafeEqual } from 'node:crypto';
import {
  clientPath,
  gmailApiBase,
  readClient,
  readToken,
  refreshAccessToken,
  scopeAllowsModify,
  tokenPath,
  tokenRequest,
  writeToken,
  type GmailClient,
} from './gmail-credentials';
import {
  GMAIL_MODIFY_SCOPE,
  MAX_GMAIL_UNREAD,
  messageFromMetadata,
  type GmailUnreadMessage,
} from './gmail-mailbox';

const AUTH_URL = 'https://accounts.google.com/o/oauth2/v2/auth';
const TOKEN_URL = 'https://oauth2.googleapis.com/token';
const CONNECT_TIMEOUT_MS = 5 * 60_000;
const LIST_PATH = '/gmail/v1/users/me/messages';

export type GmailConnectionListener = { connected?: () => Promise<void>; disconnected?: () => Promise<void> };

@Injectable()
export class GmailAuthService {
  private server: Server | null = null;
  private listeners: GmailConnectionListener[] = [];

  clientReady(): boolean {
    return readClient() !== null;
  }

  isConnected(): boolean {
    return readToken() !== null;
  }

  // True when the stored token was granted gmail.modify. An older readonly
  // token stays connected for automations but cannot act.
  canAct(): boolean {
    const token = readToken();
    return token !== null && scopeAllowsModify(token.scope);
  }

  toolsRowCreated(): boolean {
    return readToken()?.tools_row_created === true;
  }

  markToolsRowCreated(): void {
    const token = readToken();
    if (token) writeToken({ ...token, tools_row_created: true });
  }

  subscribe(listener: GmailConnectionListener): void {
    this.listeners.push(listener);
  }

  async startConnect(): Promise<{ url: string }> {
    const client = readClient();
    if (!client) {
      throw new BadRequestException(
        `Gmail OAuth istemcisi yok. Notundaki client id ve secret'ı ${clientPath()} dosyasına koy.`,
      );
    }
    await this.closeServer();
    const state = randomBytes(24).toString('hex');
    const port = await this.listen(client, state);
    const redirectUri = loopback(port);
    const url = new URL(AUTH_URL);
    url.searchParams.set('client_id', client.clientId);
    url.searchParams.set('redirect_uri', redirectUri);
    url.searchParams.set('response_type', 'code');
    url.searchParams.set('scope', GMAIL_MODIFY_SCOPE);
    url.searchParams.set('access_type', 'offline');
    url.searchParams.set('prompt', 'consent');
    url.searchParams.set('state', state);
    return { url: url.toString() };
  }

  async unreadSnapshot(): Promise<{ messages: GmailUnreadMessage[] } | null> {
    const access = await this.accessToken();
    if (!access) return null;
    const listUrl = `${gmailApiBase()}${LIST_PATH}`;
    const list = await gmailGet(
      `${listUrl}?q=${encodeURIComponent('is:unread')}&maxResults=${MAX_GMAIL_UNREAD}`,
      access,
    );
    if (!list) return null;
    const ids = messageIds(list);
    const messages: GmailUnreadMessage[] = [];
    for (const id of ids) {
      const metadata = await gmailGet(
        `${listUrl}/${encodeURIComponent(id)}?format=metadata&metadataHeaders=From&metadataHeaders=Subject`,
        access,
      );
      if (!metadata) return null;
      const message = messageFromMetadata(metadata as { payload?: { headers?: { name?: string; value?: string }[] } });
      if (message) messages.push(message);
    }
    return { messages };
  }

  disconnect(): void {
    if (existsSync(tokenPath())) unlinkSync(tokenPath());
    this.notify('disconnected');
  }

  private notify(event: keyof GmailConnectionListener): void {
    for (const listener of this.listeners) {
      void listener[event]?.().catch(() => undefined);
    }
  }

  private async accessToken(): Promise<string | null> {
    const client = readClient();
    const stored = readToken();
    if (!client || !stored) return null;
    const result = await refreshAccessToken(client, stored);
    return result.ok && typeof result.body.access_token === 'string' ? result.body.access_token : null;
  }

  private listen(client: GmailClient, state: string): Promise<number> {
    return new Promise((resolve, reject) => {
      const server = createServer((req, res) => {
        void this.handleCallback(req.url ?? '', client, state, res);
      });
      this.server = server;
      server.listen(0, '127.0.0.1', () => {
        const address = server.address();
        if (!address || typeof address === 'string') {
          reject(new BadRequestException('Gmail geri dönüş adresi açılamadı'));
          return;
        }
        resolve(address.port);
        setTimeout(() => void this.closeServer(), CONNECT_TIMEOUT_MS).unref();
      });
      server.on('error', () => {
        reject(new BadRequestException('Gmail geri dönüş adresi açılamadı'));
      });
    });
  }

  private async handleCallback(
    rawUrl: string,
    client: GmailClient,
    state: string,
    res: import('node:http').ServerResponse,
  ): Promise<void> {
    const url = new URL(rawUrl, 'http://127.0.0.1');
    if (url.pathname !== '/callback' || !safeEqual(url.searchParams.get('state') ?? '', state)) {
      res.writeHead(400, { 'Content-Type': 'text/plain; charset=utf-8' });
      res.end('Gmail bağlantısı reddedildi');
      return;
    }
    const code = url.searchParams.get('code');
    if (!code) {
      res.writeHead(400, { 'Content-Type': 'text/plain; charset=utf-8' });
      res.end('Gmail kodu gelmedi');
      return;
    }
    const port = this.server?.address();
    const redirectUri = loopback(typeof port === 'object' && port ? port.port : 0);
    const exchange = await tokenRequest({
      code,
      client_id: client.clientId,
      client_secret: client.clientSecret,
      redirect_uri: redirectUri,
      grant_type: 'authorization_code',
    });
    const token = exchange.ok ? exchange.body : null;
    if (!token?.refresh_token) {
      res.writeHead(502, { 'Content-Type': 'text/plain; charset=utf-8' });
      res.end('Gmail yenileme anahtarı gelmedi. Pencereyi kapatıp tekrar dene.');
      return;
    }
    writeToken({
      refresh_token: token.refresh_token,
      scope: typeof token.scope === 'string' ? token.scope : '',
      created_at: new Date().toISOString(),
    });
    this.notify('connected');
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    res.end('<p>Gmail bağlandı. Bu sekmeyi kapat.</p>');
    await this.closeServer();
  }

  private async closeServer(): Promise<void> {
    const server = this.server;
    this.server = null;
    if (!server) return;
    await new Promise<void>((resolve) => server.close(() => resolve()));
  }
}

function loopback(port: number): string {
  return `http://127.0.0.1:${port}/callback`;
}

function safeEqual(left: string, right: string): boolean {
  const a = Buffer.from(left);
  const b = Buffer.from(right);
  if (a.length !== b.length) return false;
  return timingSafeEqual(a, b);
}

async function gmailGet(url: string, accessToken: string): Promise<unknown | null> {
  try {
    const res = await fetch(url, {
      headers: { Authorization: `Bearer ${accessToken}` },
      signal: AbortSignal.timeout(20_000),
    });
    if (!res.ok) return null;
    return await res.json();
  } catch {
    return null;
  }
}

function messageIds(body: unknown): string[] {
  if (!body || typeof body !== 'object' || !('messages' in body)) return [];
  const messages = (body as { messages?: unknown }).messages;
  if (!Array.isArray(messages)) return [];
  return messages
    .map((item) =>
      item && typeof item === 'object' && typeof (item as { id?: unknown }).id === 'string'
        ? (item as { id: string }).id
        : '',
    )
    .filter((id) => id.length > 0);
}
