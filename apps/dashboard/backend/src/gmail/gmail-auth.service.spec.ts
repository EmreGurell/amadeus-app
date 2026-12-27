import { chmodSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { GmailAuthService } from './gmail-auth.service';
import { writeToken } from './gmail-credentials';

describe('GmailAuthService', () => {
  const dir = mkdtempSync(join(tmpdir(), 'amadeus-gmail-'));
  const clientFile = join(dir, 'client.json');
  const tokenFile = join(dir, 'token.json');
  const previousClient = process.env.AMADEUS_GMAIL_CLIENT_PATH;
  const previousToken = process.env.AMADEUS_GMAIL_TOKEN_PATH;

  beforeAll(() => {
    process.env.AMADEUS_GMAIL_CLIENT_PATH = clientFile;
    process.env.AMADEUS_GMAIL_TOKEN_PATH = tokenFile;
  });

  afterAll(() => {
    restore('AMADEUS_GMAIL_CLIENT_PATH', previousClient);
    restore('AMADEUS_GMAIL_TOKEN_PATH', previousToken);
    rmSync(dir, { recursive: true, force: true });
  });

  it('closes a loosely readable token file when it rewrites it', () => {
    writeFileSync(tokenFile, '{}');
    chmodSync(tokenFile, 0o644);
    writeToken({ refresh_token: 'r', scope: 's', created_at: 'now' });
    expect(statSync(tokenFile).mode & 0o777).toBe(0o600);
    rmSync(tokenFile);
  });

  it('refuses to start when the notebook file is missing', async () => {
    rmSync(clientFile, { force: true });
    const service = new GmailAuthService();
    await expect(service.startConnect()).rejects.toThrow(/gmail-oauth-client.json|client.json/);
  });

  it('stores only the refresh token and reads unread metadata', async () => {
    writeFileSync(
      clientFile,
      JSON.stringify({ client_id: 'client-public', client_secret: 'client-secret-value' }),
    );
    const service = new GmailAuthService();
    const realFetch = global.fetch.bind(global);
    const fetchMock = jest.spyOn(global, 'fetch').mockImplementation(async (input, init) => {
      const url = String(input);
      if (url.startsWith('http://127.0.0.1')) return realFetch(input, init);
      if (url.includes('oauth2.googleapis.com/token')) {
        const body = String(init?.body ?? '');
        expect(body).toContain('client-secret-value');
        if (body.includes('authorization_code')) {
          return json({ access_token: 'access-1', refresh_token: 'refresh-1' });
        }
        return json({ access_token: 'access-2' });
      }
      if (url.includes('q=is%3Aunread')) {
        return json({ messages: [{ id: 'm1' }] });
      }
      return json({
        payload: {
          headers: [
            { name: 'From', value: 'Bob <bob@example.com>' },
            { name: 'Subject', value: 'Konu' },
          ],
        },
      });
    });
    const started = await service.startConnect();
    const authUrl = new URL(started.url);
    const callback = `${authUrl.searchParams.get('redirect_uri')}?code=abc&state=${authUrl.searchParams.get('state')}`;
    const page = await fetch(callback);
    expect(page.status).toBe(200);
    const stored = JSON.parse(readFileSync(tokenFile, 'utf8')) as { refresh_token: string; scope: string };
    expect(stored.refresh_token).toBe('refresh-1');
    expect(stored.scope).toBe('');
    expect(service.canAct()).toBe(false);
    expect(JSON.stringify(stored)).not.toContain('client-secret-value');
    await expect(service.unreadSnapshot()).resolves.toEqual({
      messages: [{ sender: 'bob@example.com', subject: 'Konu' }],
    });
    fetchMock.mockImplementation(async () => json({}, 500));
    await expect(service.unreadSnapshot()).resolves.toBeNull();
    fetchMock.mockRestore();
  });

  it('asks for gmail.modify, stores the scope Google returned and exposes can_act', async () => {
    writeFileSync(clientFile, JSON.stringify({ client_id: 'c', client_secret: 's' }));
    const service = new GmailAuthService();
    const connected = jest.fn().mockResolvedValue(undefined);
    service.subscribe({ connected });
    const realFetch = global.fetch.bind(global);
    const granted = 'https://www.googleapis.com/auth/gmail.modify';
    const fetchMock = jest.spyOn(global, 'fetch').mockImplementation(async (input, init) => {
      if (String(input).startsWith('http://127.0.0.1')) return realFetch(input, init);
      return json({ access_token: 'a', refresh_token: 'refresh-2', scope: granted });
    });
    const started = await service.startConnect();
    const authUrl = new URL(started.url);
    expect(authUrl.searchParams.get('scope')).toBe(granted);
    expect(started.url).not.toContain('mail.google.com');
    await fetch(`${authUrl.searchParams.get('redirect_uri')}?code=abc&state=${authUrl.searchParams.get('state')}`);
    expect(JSON.parse(readFileSync(tokenFile, 'utf8')).scope).toBe(granted);
    expect(service.canAct()).toBe(true);
    expect(connected).toHaveBeenCalledTimes(1);
    fetchMock.mockRestore();
  });

  it('a user who unticks gmail.modify gets a token that cannot act', async () => {
    writeFileSync(clientFile, JSON.stringify({ client_id: 'c', client_secret: 's' }));
    const service = new GmailAuthService();
    const realFetch = global.fetch.bind(global);
    const fetchMock = jest.spyOn(global, 'fetch').mockImplementation(async (input, init) => {
      if (String(input).startsWith('http://127.0.0.1')) return realFetch(input, init);
      return json({ access_token: 'a', refresh_token: 'r', scope: 'https://www.googleapis.com/auth/gmail.readonly' });
    });
    const authUrl = new URL((await service.startConnect()).url);
    await fetch(`${authUrl.searchParams.get('redirect_uri')}?code=abc&state=${authUrl.searchParams.get('state')}`);
    expect(service.isConnected()).toBe(true);
    expect(service.canAct()).toBe(false);
    fetchMock.mockRestore();
  });

  it('keeps an old readonly token working for automations', async () => {
    writeFileSync(tokenFile, JSON.stringify({ refresh_token: 'old', scope: 'https://www.googleapis.com/auth/gmail.readonly', created_at: 'x' }));
    writeFileSync(clientFile, JSON.stringify({ client_id: 'c', client_secret: 's' }));
    const service = new GmailAuthService();
    expect(service.isConnected()).toBe(true);
    expect(service.canAct()).toBe(false);
    const fetchMock = jest.spyOn(global, 'fetch').mockImplementation(async (input) =>
      String(input).includes('token') ? json({ access_token: 'a' }) : String(input).includes('q=') ? json({ messages: [{ id: 'm1' }] })
        : json({ payload: { headers: [{ name: 'From', value: 'a@b.com' }, { name: 'Subject', value: 'S' }] } }),
    );
    await expect(service.unreadSnapshot()).resolves.toEqual({ messages: [{ sender: 'a@b.com', subject: 'S' }] });
    fetchMock.mockRestore();
  });

  it('disconnect removes the token and notifies listeners', async () => {
    writeFileSync(tokenFile, JSON.stringify({ refresh_token: 'x', scope: '', created_at: 'x' }));
    const service = new GmailAuthService();
    const disconnected = jest.fn().mockResolvedValue(undefined);
    service.subscribe({ disconnected });
    service.disconnect();
    expect(service.isConnected()).toBe(false);
    expect(disconnected).toHaveBeenCalledTimes(1);
  });
});

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });
}

function restore(name: 'AMADEUS_GMAIL_CLIENT_PATH' | 'AMADEUS_GMAIL_TOKEN_PATH', value: string | undefined) {
  if (value === undefined) delete process.env[name];
  else process.env[name] = value;
}
