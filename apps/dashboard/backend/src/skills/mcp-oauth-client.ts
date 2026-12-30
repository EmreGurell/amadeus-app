import { createHash, randomBytes } from 'node:crypto';

// The OAuth 2.1 part of the MCP specification, for a service a person signs in
// to in the browser (Linear): discovery (RFC 9728, RFC 8414), dynamic client
// registration (RFC 7591), authorization code with PKCE, refresh. No state and
// no storage here; McpOAuthService keeps both.

export interface OAuthServer {
  resource: string;
  authorization_endpoint: string;
  token_endpoint: string;
  registration_endpoint: string;
  scope: string | null;
  auth_methods: string[];
}

export interface OAuthClient {
  client_id: string;
  client_secret: string | null;
  auth_method: string;
}

export interface TokenSet {
  access_token: string;
  refresh_token: string | null;
  expires_in: number | null;
}

// rejected: the service itself said no (this sign-in is over); otherwise it may
// work a minute later.
export class OAuthError extends Error {
  constructor(message: string, readonly rejected = false) {
    super(message);
  }
}

const TIMEOUT_MS = 10_000;
const MAX_BODY_BYTES = 256 * 1024;
const CLIENT_NAME = 'Amadeus';
const LOOPBACK = new Set(['127.0.0.1', 'localhost', '[::1]']);

// Codes, tokens and the person's browser only ever go to https, or to this
// computer.
export function secureUrl(value: unknown): URL | null {
  if (typeof value !== 'string') return null;
  let url: URL;
  try {
    url = new URL(value);
  } catch {
    return null;
  }
  if (url.username || url.password || url.hash) return null;
  return url.protocol === 'https:' || (url.protocol === 'http:' && LOOPBACK.has(url.hostname)) ? url : null;
}

async function request(url: string, init: RequestInit): Promise<{ status: number; body: Record<string, unknown> | null }> {
  let response: Response;
  let text = '';
  try {
    // A redirect is not followed: the body may hold a code or a token.
    response = await fetch(url, { ...init, redirect: 'manual', signal: AbortSignal.timeout(TIMEOUT_MS) });
    const reader = response.body?.getReader();
    const decoder = new TextDecoder();
    for (let size = 0; reader; ) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > MAX_BODY_BYTES) {
        await reader.cancel();
        throw new Error('too large');
      }
      text += decoder.decode(value, { stream: true });
    }
  } catch {
    throw new OAuthError('Hizmete ulaşılamadı. İnternetini kontrol edip yeniden dene.');
  }
  try {
    const body: unknown = JSON.parse(text);
    return { status: response.status, body: body && typeof body === 'object' && !Array.isArray(body) ? (body as Record<string, unknown>) : null };
  } catch {
    return { status: response.status, body: null };
  }
}

const strings = (value: unknown): string[] => (Array.isArray(value) ? value.filter((v): v is string => typeof v === 'string') : []);

// The well-known address of `kind` for url, its path kept, then without it.
function wellKnown(url: URL, kind: string): string[] {
  const path = url.pathname.replace(/\/+$/, '');
  const bare = `${url.origin}/.well-known/${kind}`;
  return path ? [`${bare}${path}`, bare] : [bare];
}

// Where the server itself says its metadata is, in its answer to a caller
// without a token; null when it says nothing.
async function announcedMetadata(server: URL): Promise<string | null> {
  try {
    const response = await fetch(server, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json, text/event-stream' },
      body: JSON.stringify({
        jsonrpc: '2.0',
        id: 1,
        method: 'initialize',
        params: { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: CLIENT_NAME, version: '1' } },
      }),
      redirect: 'manual',
      signal: AbortSignal.timeout(TIMEOUT_MS),
    });
    await response.body?.cancel();
    const said = /resource_metadata="?([^",\s]+)/i.exec(response.headers.get('www-authenticate') ?? '')?.[1];
    return secureUrl(said)?.href ?? null;
  } catch {
    return null;
  }
}

async function firstMetadata(urls: string[], valid: (body: Record<string, unknown>) => boolean): Promise<Record<string, unknown> | null> {
  for (const url of urls) {
    const { status, body } = await request(url, { headers: { Accept: 'application/json' } });
    if (status === 200 && body && valid(body)) return body;
  }
  return null;
}

const trimmed = (url: string) => url.replace(/\/+$/, '');

export async function discover(serverUrl: string): Promise<OAuthServer> {
  const unsupported = () => new OAuthError('Bu hizmet tarayıcıdan girişi desteklemiyor.', true);
  const server = secureUrl(serverUrl);
  if (!server) throw new OAuthError('Bağlantının adresi geçersiz.', true);

  // The resource named has to be this server or a parent of it: a token is
  // never asked for on behalf of another one.
  const covers = (value: unknown) => {
    const resource = secureUrl(value);
    if (!resource || resource.origin !== server.origin) return false;
    const path = trimmed(resource.pathname);
    return server.pathname === path || trimmed(server.pathname) === path || server.pathname.startsWith(`${path}/`);
  };
  const names = (body: Record<string, unknown>) => covers(body.resource);
  let resourceInfo = await firstMetadata(wellKnown(server, 'oauth-protected-resource'), names);
  if (!resourceInfo) {
    const said = await announcedMetadata(server);
    if (said) resourceInfo = await firstMetadata([said], names);
  }
  const issuer = secureUrl(strings(resourceInfo?.authorization_servers)[0] ?? server.origin);
  if (!issuer) throw unsupported();

  const info = await firstMetadata(
    [...wellKnown(issuer, 'oauth-authorization-server'), ...wellKnown(issuer, 'openid-configuration')],
    (body) => typeof body.issuer === 'string' && trimmed(body.issuer) === trimmed(issuer.href),
  );
  const authorization = secureUrl(info?.authorization_endpoint);
  const token = secureUrl(info?.token_endpoint);
  const registration = secureUrl(info?.registration_endpoint);
  if (!info || !authorization || !token || !registration) throw unsupported();
  if (!strings(info.code_challenge_methods_supported).includes('S256')) throw unsupported();

  const scopes = strings(resourceInfo?.scopes_supported);
  return {
    resource: typeof resourceInfo?.resource === 'string' ? resourceInfo.resource : serverUrl,
    authorization_endpoint: authorization.href,
    token_endpoint: token.href,
    registration_endpoint: registration.href,
    scope: scopes.length ? scopes.join(' ') : null,
    auth_methods: strings(info.token_endpoint_auth_methods_supported),
  };
}

export async function registerClient(server: OAuthServer, redirectUri: string): Promise<OAuthClient> {
  const wanted = ['none', 'client_secret_post', 'client_secret_basic'].find((method) => server.auth_methods.includes(method)) ?? 'none';
  const { status, body } = await request(server.registration_endpoint, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
    body: JSON.stringify({
      client_name: CLIENT_NAME,
      redirect_uris: [redirectUri],
      grant_types: ['authorization_code', 'refresh_token'],
      response_types: ['code'],
      token_endpoint_auth_method: wanted,
      ...(server.scope ? { scope: server.scope } : {}),
    }),
  });
  if ((status !== 200 && status !== 201) || typeof body?.client_id !== 'string' || !body.client_id) {
    throw new OAuthError('Hizmet giriş isteğini kabul etmedi.', status >= 400 && status < 500);
  }
  return {
    client_id: body.client_id,
    client_secret: typeof body.client_secret === 'string' && body.client_secret ? body.client_secret : null,
    auth_method: typeof body.token_endpoint_auth_method === 'string' ? body.token_endpoint_auth_method : wanted,
  };
}

export function newProof(): { verifier: string; challenge: string; state: string } {
  const verifier = randomBytes(32).toString('base64url');
  return {
    verifier,
    challenge: createHash('sha256').update(verifier).digest('base64url'),
    state: randomBytes(24).toString('base64url'),
  };
}

export function authorizationUrl(
  server: OAuthServer,
  client: OAuthClient,
  redirectUri: string,
  proof: { challenge: string; state: string },
): string {
  const url = new URL(server.authorization_endpoint);
  const params: Record<string, string> = {
    response_type: 'code',
    client_id: client.client_id,
    redirect_uri: redirectUri,
    state: proof.state,
    code_challenge: proof.challenge,
    code_challenge_method: 'S256',
    resource: server.resource,
    ...(server.scope ? { scope: server.scope } : {}),
  };
  for (const [key, value] of Object.entries(params)) url.searchParams.set(key, value);
  return url.href;
}

async function tokenRequest(tokenEndpoint: string, client: OAuthClient, params: Record<string, string>): Promise<TokenSet> {
  const form = new URLSearchParams(params);
  const headers: Record<string, string> = { 'Content-Type': 'application/x-www-form-urlencoded', Accept: 'application/json' };
  if (client.client_secret && client.auth_method === 'client_secret_basic') {
    const pair = `${encodeURIComponent(client.client_id)}:${encodeURIComponent(client.client_secret)}`;
    headers.Authorization = `Basic ${Buffer.from(pair).toString('base64')}`;
  } else {
    form.set('client_id', client.client_id);
    if (client.client_secret && client.auth_method !== 'none') form.set('client_secret', client.client_secret);
  }
  const { status, body } = await request(tokenEndpoint, { method: 'POST', headers, body: form.toString() });
  if (status !== 200) {
    // Too many requests and a server's own trouble pass; only a named refusal
    // ends the sign-in.
    const refused = ['invalid_grant', 'invalid_client', 'unauthorized_client'].includes(String(body?.error));
    throw new OAuthError('Hizmet girişi tamamlamadı. Yeniden dene.', refused);
  }
  const { access_token: access, refresh_token: refresh, expires_in: seconds, token_type: type } = body ?? {};
  // It goes into a request header as it is.
  if (typeof access !== 'string' || !/^[\x21-\x7e]+$/.test(access) || (type !== undefined && String(type).toLowerCase() !== 'bearer')) {
    throw new OAuthError('Hizmetin giriş yanıtı geçersiz.');
  }
  const lifetime = Number(seconds);
  return {
    access_token: access,
    refresh_token: typeof refresh === 'string' && refresh ? refresh : null,
    expires_in: seconds != null && Number.isFinite(lifetime) && lifetime > 0 ? lifetime : null,
  };
}

export function exchangeCode(
  server: OAuthServer,
  client: OAuthClient,
  code: string,
  verifier: string,
  redirectUri: string,
): Promise<TokenSet> {
  return tokenRequest(server.token_endpoint, client, {
    grant_type: 'authorization_code',
    code,
    redirect_uri: redirectUri,
    code_verifier: verifier,
    resource: server.resource,
  });
}

export function refreshTokens(tokenEndpoint: string, client: OAuthClient, refreshToken: string, resource: string): Promise<TokenSet> {
  return tokenRequest(tokenEndpoint, client, { grant_type: 'refresh_token', refresh_token: refreshToken, resource });
}
