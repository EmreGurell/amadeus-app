import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';

// In-process fake of the Gmail REST API and the OAuth token endpoint.
// Query support is just what the MCP server sends: in:inbox, in:sent,
// newer_than:Nd, from:"x", (to:"x" OR cc:"x" OR bcc:"x"), is:unread, words.

export type FakeMessage = {
  id: string;
  threadId: string;
  labelIds: string[];
  internalDate: number;
  headers: { name: string; value: string }[];
  snippet: string;
  parts?: unknown[];
  mimeType?: string;
  bodyData?: string;
};

// `raw` holds the exact request bytes of a media upload (message/rfc822), which `body` cannot carry.
export type LoggedRequest = { method: string; path: string; body: unknown; auth: string; contentType?: string; raw?: Buffer };

const UPLOAD_SEND = '/upload/gmail/v1/users/me/messages/send';

const DAY = 86_400_000;
const b64url = (s: string) => Buffer.from(s, 'utf8').toString('base64url');

export class FakeGmail {
  messages = new Map<string, FakeMessage>();
  requests: LoggedRequest[] = [];
  tokenCalls = 0;
  tokenScope: string | undefined;
  expiresIn = 3600;
  failures: { match: RegExp; status: number; times: number; body?: unknown }[] = [];
  private server: Server | null = null;
  private counter = 0;
  baseUrl = '';

  async start(): Promise<void> {
    this.server = createServer((req, res) => void this.handle(req, res));
    await new Promise<void>((resolve) => this.server!.listen(0, '127.0.0.1', resolve));
    const address = this.server.address();
    if (!address || typeof address === 'string') throw new Error('fake gmail did not bind');
    this.baseUrl = `http://127.0.0.1:${address.port}`;
  }

  async stop(): Promise<void> {
    await new Promise<void>((resolve) => this.server?.close(() => resolve()));
  }

  add(options: {
    from?: string;
    to?: string;
    subject?: string;
    labels?: string[];
    daysAgo?: number;
    body?: string;
    html?: string;
    headers?: [string, string][];
    attachment?: string;
    threadId?: string;
    id?: string;
  }): FakeMessage {
    const id = options.id ?? `m${(++this.counter).toString(16).padStart(6, '0')}`;
    const headers = [
      { name: 'From', value: options.from ?? 'Someone <someone@example.com>' },
      { name: 'To', value: options.to ?? 'me@example.com' },
      { name: 'Subject', value: options.subject ?? 'Subject' },
      { name: 'Date', value: 'Mon, 1 Jan 2026 10:00:00 +0000' },
      ...(options.headers ?? []).map(([name, value]) => ({ name, value })),
    ];
    const parts: unknown[] = [];
    if (options.body !== undefined) parts.push({ mimeType: 'text/plain', body: { data: b64url(options.body) } });
    if (options.html !== undefined) parts.push({ mimeType: 'text/html', body: { data: b64url(options.html) } });
    if (options.attachment) parts.push({ mimeType: 'application/pdf', filename: options.attachment, body: { attachmentId: 'a1' } });
    const message: FakeMessage = {
      id,
      threadId: options.threadId ?? `t-${id}`,
      labelIds: options.labels ?? ['INBOX'],
      internalDate: Date.now() - (options.daysAgo ?? 1) * DAY,
      headers,
      snippet: options.subject ?? '',
      parts,
    };
    this.messages.set(id, message);
    return message;
  }

  failNext(match: RegExp, status: number, times = 1, body?: unknown): void {
    this.failures.push({ match, status, times, body });
  }

  count(method: string, pattern: RegExp): number {
    return this.requests.filter((r) => r.method === method && pattern.test(r.path)).length;
  }

  private matches(message: FakeMessage, query: string): boolean {
    let q = query;
    const group = q.match(/\((?:to|cc|bcc):"[^"]+"(?: OR (?:to|cc|bcc):"[^"]+")*\)/);
    if (group) {
      q = q.replace(group[0], '');
      const targets = [...group[0].matchAll(/"([^"]+)"/g)].map((m) => m[1].toLowerCase());
      const recipients = message.headers
        .filter((h) => ['to', 'cc', 'bcc'].includes(h.name.toLowerCase()))
        .map((h) => h.value.toLowerCase())
        .join(' ');
      if (!targets.some((target) => recipients.includes(target))) return false;
    }
    for (const token of q.match(/(?:[a-z_]+:"[^"]*"|\S+)/g) ?? []) {
      if (token === 'in:inbox') {
        if (!message.labelIds.includes('INBOX')) return false;
      } else if (token === 'in:sent') {
        if (!message.labelIds.includes('SENT')) return false;
      } else if (token === 'is:unread') {
        if (!message.labelIds.includes('UNREAD')) return false;
      } else if (token.startsWith('newer_than:')) {
        const days = Number(token.slice(11, -1));
        if (message.internalDate < Date.now() - days * DAY) return false;
      } else if (token.startsWith('from:')) {
        const wanted = token.slice(5).replace(/"/g, '').toLowerCase();
        const from = message.headers.find((h) => h.name === 'From')?.value.toLowerCase() ?? '';
        if (!from.includes(wanted)) return false;
      } else if (!message.headers.some((h) => h.value.toLowerCase().includes(token.toLowerCase()))) {
        return false;
      }
    }
    return true;
  }

  private async handle(req: IncomingMessage, res: ServerResponse): Promise<void> {
    const chunks: Buffer[] = [];
    for await (const chunk of req) chunks.push(chunk as Buffer);
    const bytes = Buffer.concat(chunks);
    const raw = bytes.toString('utf8');
    const url = new URL(req.url ?? '/', this.baseUrl);
    const method = req.method ?? 'GET';
    const send = (status: number, body: unknown) => {
      res.writeHead(status, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify(body));
    };

    if (url.pathname === '/token') {
      this.tokenCalls++;
      if (this.failures.some((f) => f.match.test('/token') && f.times > 0)) {
        const failure = this.failures.find((f) => f.match.test('/token') && f.times > 0)!;
        failure.times--;
        return send(failure.status, { error: 'invalid_grant' });
      }
      return send(200, {
        access_token: `access-${this.tokenCalls}`,
        expires_in: this.expiresIn,
        ...(this.tokenScope ? { scope: this.tokenScope } : {}),
      });
    }

    const isUpload = url.pathname === UPLOAD_SEND;
    let body: unknown = null;
    if (raw && !isUpload) {
      try {
        body = JSON.parse(raw);
      } catch {
        body = raw;
      }
    }
    this.requests.push({
      method,
      path: `${url.pathname}${url.search}`,
      body,
      auth: req.headers.authorization ?? '',
      contentType: req.headers['content-type'],
      ...(isUpload ? { raw: bytes } : {}),
    });

    const failure = this.failures.find((f) => f.match.test(`${method} ${url.pathname}`) && f.times > 0);
    if (failure) {
      failure.times--;
      return send(failure.status, failure.body ?? { error: { message: 'SECRET-BODY-TEXT', errors: [] } });
    }

    if (isUpload) {
      if (method !== 'POST' || url.searchParams.get('uploadType') !== 'media') return send(400, {});
      return send(200, { id: `sent${++this.counter}`, threadId: 'tx', labelIds: ['SENT'] });
    }

    const base = '/gmail/v1/users/me/messages';
    if (!url.pathname.startsWith(base)) return send(404, {});
    const rest = url.pathname.slice(base.length);

    if (rest === '' && method === 'GET') {
      const q = url.searchParams.get('q') ?? '';
      const max = Number(url.searchParams.get('maxResults') ?? 100);
      const offset = Number(url.searchParams.get('pageToken') ?? 0);
      const all = [...this.messages.values()]
        .filter((m) => !m.labelIds.includes('TRASH') && this.matches(m, q))
        .sort((a, b) => b.internalDate - a.internalDate);
      const page = all.slice(offset, offset + max);
      return send(200, {
        ...(page.length ? { messages: page.map((m) => ({ id: m.id, threadId: m.threadId })) } : {}),
        ...(offset + max < all.length ? { nextPageToken: String(offset + max) } : {}),
      });
    }
    if (rest === '/send' && method === 'POST') {
      const id = `sent${++this.counter}`;
      const threadId = (body as { threadId?: string }).threadId ?? 'tx';
      return send(200, { id, threadId, labelIds: ['SENT'] });
    }
    const match = rest.match(/^\/([^/]+)(?:\/(trash|untrash))?$/);
    const message = match ? this.messages.get(decodeURIComponent(match[1])) : undefined;
    if (!match || !message) return send(404, { error: { message: 'not found' } });
    if (match[2] === 'trash' && method === 'POST') {
      message.labelIds = [...message.labelIds.filter((l) => l !== 'INBOX'), 'TRASH'];
      return send(200, { id: message.id });
    }
    if (match[2] === 'untrash' && method === 'POST') {
      message.labelIds = [...message.labelIds.filter((l) => l !== 'TRASH'), 'INBOX'];
      return send(200, { id: message.id });
    }
    if (method === 'GET') {
      const format = url.searchParams.get('format');
      const wanted = url.searchParams.getAll('metadataHeaders').map((h) => h.toLowerCase());
      const headers =
        format === 'metadata' ? message.headers.filter((h) => wanted.includes(h.name.toLowerCase())) : message.headers;
      return send(200, {
        id: message.id,
        threadId: message.threadId,
        labelIds: message.labelIds,
        snippet: message.snippet,
        internalDate: String(message.internalDate),
        payload: {
          headers,
          ...(format === 'full' ? { mimeType: 'multipart/mixed', parts: message.parts } : {}),
        },
      });
    }
    return send(405, {});
  }
}

export function decodeRaw(rawBase64Url: string): { headers: Record<string, string>; text: string; source: string } {
  const source = Buffer.from(rawBase64Url, 'base64url').toString('utf8');
  const [head, ...rest] = source.split('\r\n\r\n');
  const unfolded = head.replace(/\r\n[ \t]+/g, ' ');
  const headers: Record<string, string> = {};
  for (const line of unfolded.split('\r\n')) {
    const i = line.indexOf(':');
    headers[line.slice(0, i).toLowerCase()] = line.slice(i + 1).trim();
  }
  const text = Buffer.from(rest.join('\r\n\r\n').replace(/\r\n/g, ''), 'base64').toString('utf8');
  return { headers, text, source };
}
