import { existsSync, mkdtempSync, readdirSync, rmSync, statSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb } from '../db/client';
import { EventsService } from '../events/events.service';
import { McpOAuthService } from './mcp-oauth.service';
import { SkillSecretsService } from './skill-secrets.service';
import { SkillsService } from './skills.service';

const REDIRECT = 'http://127.0.0.1:5123/callback';

// A real http server in the service's place, and a gateway that only listens.
describe('McpOAuthService', () => {
  let dir: string;
  let previousDir: string | undefined;
  let server: Server;
  let base: string;
  let asked: { path: string; body: Record<string, string> }[];
  let gatewayGot: { method: string; path: string; body: any }[];
  let token: (body: Record<string, string>) => { status: number; body: object };
  let metadata: Record<string, unknown>;
  let resource: Record<string, unknown> | null;
  let announced: string | null;
  let skills: SkillsService;
  let secrets: SkillSecretsService;
  let oauth: McpOAuthService;
  let now: jest.SpyInstance | undefined;

  beforeEach(async () => {
    dir = mkdtempSync(join(tmpdir(), 'amadeus-oauth-'));
    previousDir = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = dir;
    asked = [];
    announced = null;
    gatewayGot = [];
    let issued = 0;
    token = () => ({ status: 200, body: { access_token: `access-${++issued}`, refresh_token: `refresh-${issued}`, expires_in: 86400, token_type: 'Bearer' } });
    server = createServer((req, res) => {
      let raw = '';
      req.on('data', (chunk) => (raw += chunk));
      req.on('end', () => {
        const path = req.url!;
        const send = (status: number, body: unknown, headers: object = {}) => {
          res.writeHead(status, { 'Content-Type': 'application/json', ...headers });
          res.end(JSON.stringify(body));
        };
        if (path.startsWith('/v1/')) {
          gatewayGot.push({ method: req.method!, path, body: raw ? JSON.parse(raw) : null });
          return send(200, {});
        }
        if (path === '/.well-known/oauth-protected-resource/mcp') return resource ? send(200, resource) : send(404, {});
        if (path === '/elsewhere') return send(200, { resource: `${base}/mcp`, authorization_servers: [`${base}/tenant`], scopes_supported: ['special'] });
        if (path === '/mcp') return send(401, {}, announced ? { 'WWW-Authenticate': `Bearer realm="x", resource_metadata="${announced}", scope="a"` } : {});
        if (path === '/.well-known/oauth-authorization-server') return send(200, metadata);
        const body = req.headers['content-type']?.includes('json')
          ? (JSON.parse(raw) as Record<string, string>)
          : Object.fromEntries(new URLSearchParams(raw));
        asked.push({ path, body });
        if (path === '/register') return send(201, { client_id: 'client-1', token_endpoint_auth_method: 'none' });
        if (path === '/token') {
          const answer = token(body);
          return send(answer.status, answer.body);
        }
        if (path === '/moved') return send(307, {}, { Location: '/token' });
        send(404, {});
      });
    });
    await new Promise<void>((done) => server.listen(0, '127.0.0.1', done));
    base = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
    process.env.AMADEUS_GATEWAY_URL = base;
    metadata = {
      issuer: base,
      authorization_endpoint: `${base}/authorize`,
      token_endpoint: `${base}/token`,
      registration_endpoint: `${base}/register`,
      token_endpoint_auth_methods_supported: ['client_secret_basic', 'none'],
      code_challenge_methods_supported: ['S256'],
    };
    resource = { resource: `${base}/mcp`, authorization_servers: [base], scopes_supported: ['read', 'write'] };
    const db = createDb(':memory:');
    const events = new EventsService(db);
    secrets = new SkillSecretsService();
    skills = new SkillsService(db, secrets, new AgentsService(db, events), events);
    oauth = new McpOAuthService(skills, secrets);
  });

  afterEach(async () => {
    now?.mockRestore();
    now = undefined;
    await new Promise((done) => server.close(done));
    delete process.env.AMADEUS_GATEWAY_URL;
    process.env.AMADEUS_SECRETS_DIR = previousDir;
    rmSync(dir, { recursive: true, force: true });
  });

  const signIn = async (extra: { skill_id?: string } = {}) => {
    const flow = await oauth.start({ url: `${base}/mcp`, redirect_uri: REDIRECT });
    return oauth.finish({ flow_id: flow.flow_id, code: 'the-code', name: 'Linear', description: 'd', ...extra });
  };
  const later = (ms: number) => {
    const at = Date.now() + ms;
    now?.mockRestore();
    now = jest.spyOn(Date, 'now').mockReturnValue(at);
  };
  const lastToken = () => gatewayGot.filter((one) => one.path.startsWith('/v1/skills')).at(-1)?.body.connection.bearer_token_env;
  const HOUR = 3_600_000;

  it('sends the person to the service with a PKCE proof, and trades the code for the token', async () => {
    const flow = await oauth.start({ url: `${base}/mcp`, redirect_uri: REDIRECT });
    const page = new URL(flow.authorization_url);
    const query = Object.fromEntries(page.searchParams);
    expect(page.href.startsWith(`${base}/authorize?`)).toBe(true);
    expect(query).toMatchObject({ response_type: 'code', client_id: 'client-1', redirect_uri: REDIRECT, state: flow.state,
      code_challenge_method: 'S256', resource: `${base}/mcp`, scope: 'read write' });
    expect(asked[0].body).toMatchObject({ redirect_uris: [REDIRECT], token_endpoint_auth_method: 'none' });

    const view = await oauth.finish({ flow_id: flow.flow_id, code: 'the-code', name: 'Linear', description: 'd', botless: true });
    expect(view.botless).toBe(true);
    const exchange = asked.at(-1)!.body;
    expect(exchange).toMatchObject({ grant_type: 'authorization_code', code: 'the-code', client_id: 'client-1', redirect_uri: REDIRECT, resource: `${base}/mcp` });
    expect(createHash('sha256').update(exchange.code_verifier).digest('base64url')).toBe(query.code_challenge);
    expect(view.connection).toEqual({ transport: 'http', url: `${base}/mcp`, bearer_token_env: '$SECRET:bearer_token', oauth: 'signed_in' });
    expect(lastToken()).toBe('access-1');
    expect(JSON.stringify(gatewayGot)).not.toContain('refresh-1');
    if (process.platform !== 'win32') for (const file of readdirSync(dir)) expect(statSync(join(dir, file)).mode & 0o777).toBe(0o600);

    await expect(oauth.finish({ flow_id: flow.flow_id, code: 'the-code', name: 'x', description: 'd' })).rejects.toThrow('süresi doldu');
  });

  it('works with a service that names no resource', async () => {
    resource = null;
    expect((await signIn()).connection).toMatchObject({ oauth: 'signed_in' });
  });

  it.each([
    ['no registration', () => { delete metadata.registration_endpoint; }],
    ['no PKCE', () => { metadata.code_challenge_methods_supported = ['plain']; }],
    ['another issuer', () => { metadata.issuer = 'https://example.com'; }],
    ['a token address in the clear', () => { metadata.token_endpoint = 'http://example.com/token'; }],
  ])('refuses a service with %s', async (_, spoil) => {
    spoil();
    await expect(oauth.start({ url: `${base}/mcp`, redirect_uri: REDIRECT })).rejects.toThrow('desteklemiyor');
  });

  it.each(['http://example.com/callback', 'https://127.0.0.1/callback', 'x'])('takes no answer at %s', async (redirect_uri) => {
    await expect(oauth.start({ url: `${base}/mcp`, redirect_uri })).rejects.toThrow('redirect_uri');
    expect(asked).toHaveLength(0);
  });

  it('does not carry the code on to where the service redirects', async () => {
    metadata.token_endpoint = `${base}/moved`;
    await expect(signIn()).rejects.toThrow('tamamlamadı');
    expect(asked.map((one) => one.path)).toEqual(['/register', '/moved']);
    expect(skills.list()).toHaveLength(0);
  });

  it('renews the token before it ends, each refresh token once', async () => {
    const { id } = await signIn();
    await oauth.renewDue();
    expect(lastToken()).toBe('access-1');
    later(23.6 * HOUR);
    await Promise.all([oauth.renewDue(), oauth.renewDue()]);
    expect(asked.at(-1)!.body).toMatchObject({ grant_type: 'refresh_token', refresh_token: 'refresh-1', client_id: 'client-1', resource: `${base}/mcp` });
    expect(lastToken()).toBe('access-2');
    await oauth.renewDue();
    expect(lastToken()).toBe('access-2');
    later(24 * HOUR);
    await oauth.renewDue();
    expect(asked.at(-1)!.body.refresh_token).toBe('refresh-2');
    expect(lastToken()).toBe('access-3');
    expect(skills.get(id).connection).toMatchObject({ oauth: 'signed_in', bearer_token_env: '$SECRET:bearer_token' });
  });

  it('tries again after a failure, and asks for a new sign-in after a refusal', async () => {
    const { id } = await signIn();
    const state = () => (skills.get(id).connection as { oauth?: string }).oauth;
    later(24 * HOUR);
    const works = token;
    token = () => ({ status: 503, body: {} });
    await oauth.renewDue();
    expect(state()).toBe('signed_in');
    token = () => ({ status: 400, body: { error: 'invalid_grant' } });
    await oauth.renewDue();
    expect(state()).toBe('expired');
    const count = asked.length;
    await oauth.renewDue();
    expect(asked).toHaveLength(count);

    token = works;
    const again = await signIn({ skill_id: id });
    expect(again.id).toBe(id);
    expect(state()).toBe('signed_in');
    expect(lastToken()).toBe('access-2');
    expect(skills.list()).toHaveLength(1);
  });

  it('renews a token whose life the service does not tell', async () => {
    let issued = 0;
    token = () => ({ status: 200, body: { access_token: `access-${++issued}`, refresh_token: `refresh-${issued}` } });
    await signIn();
    later(0.6 * HOUR);
    await oauth.renewDue();
    expect(lastToken()).toBe('access-2');
    later(0.6 * HOUR);
    await oauth.renewDue();
    expect(lastToken()).toBe('access-3');
  });

  it('does not take a file it cannot read for a sign-in that ended', async () => {
    const { id } = await signIn();
    const read = jest.spyOn(secrets, 'readSignIn').mockImplementation(() => { throw new Error('EIO'); });
    await oauth.renewDue();
    read.mockRestore();
    expect(skills.get(id).connection).toMatchObject({ oauth: 'signed_in' });
    rmSync(join(dir, `skill-${id}-sign_in.txt`));
    await oauth.renewDue();
    expect(skills.get(id).connection).toMatchObject({ oauth: 'expired' });
  });

  it('drops a renewal for a connection that was removed meanwhile', async () => {
    const { id } = await signIn();
    later(24 * HOUR);
    const renewing = oauth.renewDue();
    await skills.remove(id);
    await renewing;
    expect(readdirSync(dir)).toEqual([]);
  });

  it('keeps the sign-in through an edit, and ends it with another key or address', async () => {
    const { id } = await signIn();
    const file = join(dir, `skill-${id}-sign_in.txt`);
    const url = `${base}/mcp`;
    const kept = { transport: 'http', url, bearer_token_env: '$SECRET:bearer_token' };
    expect((await skills.update(id, { connection: kept })).connection).toMatchObject({ oauth: 'signed_in' });
    expect(existsSync(file)).toBe(true);

    expect((await skills.update(id, { connection: { ...kept, bearer_token_env: 'my-key' } })).connection).toEqual(kept);
    expect(lastToken()).toBe('my-key');
    expect(existsSync(file)).toBe(false);
    // Back from the key to the sign-in.
    expect((await signIn({ skill_id: id })).connection).toMatchObject({ oauth: 'signed_in' });
    expect(existsSync(file)).toBe(true);

    const other = await signIn();
    const moved = await skills.update(other.id, { connection: { ...kept, url: 'https://example.com/mcp' } });
    expect(moved.connection).toEqual({ transport: 'http', url: 'https://example.com/mcp' });
    expect(lastToken()).toBeUndefined();
    await expect(signIn({ skill_id: other.id })).rejects.toThrow('değişmiş');
  });

  it('signs in to a connection that was added without a key', async () => {
    const { id } = await skills.create({ name: 'Elle', description: 'd', type: 'mcp', source: 'authored', connection: { transport: 'http', url: `${base}/mcp`, observe_tool: 'x' } });
    expect((await signIn({ skill_id: id })).connection).toEqual({ transport: 'http', url: `${base}/mcp`, observe_tool: 'x', bearer_token_env: '$SECRET:bearer_token', oauth: 'signed_in' });
    expect(lastToken()).toBe('access-1');
  });

  it("works on a plugin's connection, and follows its next version to the same address only", async () => {
    const { id } = await skills.create({ name: 'p', description: 'd', type: 'mcp', source: 'authored', connection: { transport: 'http', url: `${base}/mcp` } }, { pluginId: 'demo' });
    await signIn({ skill_id: id });
    // The app sends the connection back without the mark.
    const sent = { transport: 'http', url: `${base}/mcp`, bearer_token_env: '$SECRET:bearer_token' };
    expect((await skills.update(id, { name: 'q', connection: sent })).connection).toMatchObject({ oauth: 'signed_in' });
    expect((await skills.replaceApprovedConnection(id, { transport: 'http', url: `${base}/mcp`, observe_tool: 'y' })).connection)
      .toMatchObject({ oauth: 'signed_in', observe_tool: 'y', bearer_token_env: '$SECRET:bearer_token' });
    expect(lastToken()).toBe('access-1');
    expect((await skills.replaceApprovedConnection(id, { transport: 'http', url: `${base}/other` })).connection).toEqual({ transport: 'http', url: `${base}/other` });
    expect(readdirSync(dir)).toEqual([]);
  });

  it('finds the metadata where the server itself says it is', async () => {
    announced = `${base}/elsewhere`;
    resource = null;
    metadata.issuer = `${base}/tenant`;
    const flow = await oauth.start({ url: `${base}/mcp`, redirect_uri: REDIRECT });
    expect(new URL(flow.authorization_url).searchParams.get('scope')).toBe('special');
  });

  it('takes no word of a sign-in from a request', async () => {
    const view = await skills.create({ name: 'x', description: 'd', type: 'mcp', source: 'authored', connection: { transport: 'http', url: `${base}/mcp`, oauth: 'signed_in' } });
    expect(view.connection).toEqual({ transport: 'http', url: `${base}/mcp` });
    expect((await skills.update(view.id, { connection: { transport: 'http', url: `${base}/mcp`, oauth: 'signed_in' } })).connection).toEqual({ transport: 'http', url: `${base}/mcp` });
  });
});
