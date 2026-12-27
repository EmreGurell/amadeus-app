import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { GMAIL_MODIFY_SCOPE } from './gmail-mailbox';

// Shared by GmailAuthService (backend) and the stdio MCP server, which run in
// different processes but read the same client file and token file.

const DEFAULT_API_BASE = 'https://gmail.googleapis.com';
const DEFAULT_TOKEN_URL = 'https://oauth2.googleapis.com/token';
const TOKEN_TIMEOUT_MS = 15_000;

export type GmailClient = { clientId: string; clientSecret: string };
export type StoredGmailToken = {
  refresh_token: string;
  scope: string;
  created_at: string;
  tools_row_created?: boolean;
};
export type TokenBody = { access_token?: string; refresh_token?: string; scope?: string; expires_in?: number };
export type TokenResult = { ok: true; body: TokenBody } | { ok: false; status: number };

export function clientPath(): string {
  return (
    process.env.AMADEUS_GMAIL_CLIENT_PATH ||
    join(homedir(), '.amadeus', 'secrets', 'gmail-oauth-client.json')
  );
}

export function tokenPath(): string {
  return (
    process.env.AMADEUS_GMAIL_TOKEN_PATH ||
    join(homedir(), '.amadeus', 'dashboard', 'gmail-token.json')
  );
}

// Test-only override: only a loopback http URL is accepted, anything else is
// ignored so a stray variable can never redirect real tokens to another host.
function loopbackOverride(name: string, raw: string | undefined, fallback: string): string {
  if (!raw) return fallback;
  try {
    const url = new URL(raw);
    const loopback = ['127.0.0.1', 'localhost', '[::1]'].includes(url.hostname);
    if (url.protocol === 'http:' && loopback) return raw.replace(/\/+$/, '');
  } catch {
    // fall through to the note below
  }
  process.stderr.write(`${name} ignored: only a loopback http URL is allowed\n`);
  return fallback;
}

export function gmailApiBase(): string {
  return loopbackOverride('AMADEUS_GMAIL_API_BASE', process.env.AMADEUS_GMAIL_API_BASE, DEFAULT_API_BASE);
}

export function gmailTokenUrl(): string {
  return loopbackOverride('AMADEUS_GMAIL_TOKEN_URL', process.env.AMADEUS_GMAIL_TOKEN_URL, DEFAULT_TOKEN_URL);
}

export function readClient(): GmailClient | null {
  if (!existsSync(clientPath())) return null;
  try {
    const parsed = JSON.parse(readFileSync(clientPath(), 'utf8')) as {
      client_id?: unknown;
      client_secret?: unknown;
    };
    if (typeof parsed.client_id !== 'string' || typeof parsed.client_secret !== 'string') {
      return null;
    }
    if (!parsed.client_id.trim() || !parsed.client_secret.trim()) return null;
    return { clientId: parsed.client_id.trim(), clientSecret: parsed.client_secret.trim() };
  } catch {
    return null;
  }
}

export function readToken(): StoredGmailToken | null {
  if (!existsSync(tokenPath())) return null;
  try {
    const parsed = JSON.parse(readFileSync(tokenPath(), 'utf8')) as StoredGmailToken;
    if (typeof parsed.refresh_token !== 'string' || !parsed.refresh_token) return null;
    return parsed;
  } catch {
    return null;
  }
}

export function writeToken(stored: StoredGmailToken): void {
  mkdirSync(dirname(tokenPath()), { recursive: true, mode: 0o700 });
  // The mode of writeFileSync only counts for a new file.
  if (existsSync(tokenPath())) chmodSync(tokenPath(), 0o600);
  writeFileSync(tokenPath(), JSON.stringify(stored), { mode: 0o600 });
}

export function scopeAllowsModify(scope: string | undefined): boolean {
  return (scope ?? '').split(/\s+/).includes(GMAIL_MODIFY_SCOPE);
}

export async function tokenRequest(fields: Record<string, string>): Promise<TokenResult> {
  try {
    const res = await fetch(gmailTokenUrl(), {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: new URLSearchParams(fields),
      signal: AbortSignal.timeout(TOKEN_TIMEOUT_MS),
    });
    if (!res.ok) return { ok: false, status: res.status };
    return { ok: true, body: (await res.json()) as TokenBody };
  } catch {
    return { ok: false, status: 0 };
  }
}

export function refreshAccessToken(client: GmailClient, token: StoredGmailToken): Promise<TokenResult> {
  return tokenRequest({
    client_id: client.clientId,
    client_secret: client.clientSecret,
    refresh_token: token.refresh_token,
    grant_type: 'refresh_token',
  });
}
