import { mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { AgentsService } from '../agents/agents.service';
import { createDb, type DrizzleDb } from '../db/client';
import { agents } from '../db/schema';
import { EventsService } from '../events/events.service';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { writeToken } from './gmail-credentials';
import { GmailAuthService } from './gmail-auth.service';
import { GMAIL_TOOLS_SKILL_ID, GmailToolsConnectorService } from './gmail-tools-connector.service';

const MODIFY = 'https://www.googleapis.com/auth/gmail.modify';
const READONLY = 'https://www.googleapis.com/auth/gmail.readonly';

describe('GmailToolsConnectorService', () => {
  let dir: string;
  let db: DrizzleDb;
  let skills: SkillsService;
  let gmail: GmailAuthService;
  let connector: GmailToolsConnectorService;
  let fetchMock: jest.Mock;
  const saved = {
    token: process.env.AMADEUS_GMAIL_TOKEN_PATH,
    secrets: process.env.AMADEUS_SECRETS_DIR,
    outbox: process.env.AMADEUS_GMAIL_OUTBOX,
  };

  const connect = (scope: string) =>
    writeToken({ refresh_token: 'r', scope, created_at: new Date().toISOString() });

  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'amadeus-gmail-conn-'));
    process.env.AMADEUS_GMAIL_TOKEN_PATH = join(dir, 'token.json');
    process.env.AMADEUS_SECRETS_DIR = join(dir, 'secrets');
    // Never the real ~/Documents: ensure creates this folder.
    process.env.AMADEUS_GMAIL_OUTBOX = join(dir, 'Amadeus Ekler');
    db = createDb(':memory:');
    const events = new EventsService(db);
    const secrets = new SkillSecretsService();
    skills = new SkillsService(db, secrets, new AgentsService(db, events), events);
    gmail = new GmailAuthService();
    connector = new GmailToolsConnectorService(gmail, skills, secrets);
    fetchMock = jest.fn().mockResolvedValue({ ok: true, status: 200 });
    global.fetch = fetchMock as unknown as typeof fetch;
  });

  afterEach(() => {
    rmSync(dir, { recursive: true, force: true });
    process.env.AMADEUS_GMAIL_TOKEN_PATH = saved.token;
    process.env.AMADEUS_SECRETS_DIR = saved.secrets;
    if (saved.outbox === undefined) delete process.env.AMADEUS_GMAIL_OUTBOX;
    else process.env.AMADEUS_GMAIL_OUTBOX = saved.outbox;
  });

  it('does nothing when Gmail is not connected or the token is readonly', async () => {
    await connector.ensure({ activate: true });
    expect(skills.find(GMAIL_TOOLS_SKILL_ID)).toBeNull();
    connect(READONLY);
    expect(gmail.isConnected()).toBe(true);
    expect(gmail.canAct()).toBe(false);
    await connector.ensure({ activate: true });
    expect(skills.find(GMAIL_TOOLS_SKILL_ID)).toBeNull();
  });

  it('creates one stdio mcp skill with the shipped policy', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    const row = skills.get(GMAIL_TOOLS_SKILL_ID);
    expect(row).toMatchObject({ id: 'gmail-tools', name: 'Gmail', type: 'mcp', active: true });
    expect(row.description).toMatch(/Gmail/);
    const conn = row.connection as { transport: string; command: string; args: string[]; env: Record<string, string> };
    expect(conn).toMatchObject({ transport: 'stdio', command: process.execPath });
    expect(conn.args).toEqual([expect.stringMatching(/mcp[\\/]main\.js$/)]);
    // env values are stored as secret references, real values resolved for the gateway push
    expect(Object.values(conn.env).every((v) => v.startsWith('$SECRET:'))).toBe(true);
    const pushed = JSON.parse(
      (fetchMock.mock.calls.find(([url, init]) => String(url).endsWith('/v1/skills') && init.method === 'POST')![1] as RequestInit).body as string,
    );
    expect(pushed.connection.env.HOME).toBeTruthy();
    expect(pushed.connection.env.AMADEUS_GMAIL_TOKEN_PATH).toBe(join(dir, 'token.json'));
    expect(Object.keys(pushed.connection.env).sort()).toEqual(['AMADEUS_GMAIL_CLIENT_PATH', 'AMADEUS_GMAIL_OUTBOX', 'AMADEUS_GMAIL_TOKEN_PATH', 'HOME']);
    expect(pushed.connection.env.AMADEUS_GMAIL_OUTBOX).toBe(join(dir, 'Amadeus Ekler'));

    // The gateway names the single stdio slot "stdio"; that is the policy key.
    const policy = row.mcp_policy!;
    expect(Object.keys(policy.servers)).toEqual(['stdio']);
    const server = policy.servers.stdio;
    expect(server.default).toEqual({ effect: 'unknown', approval: 'prompt' });
    const READ = ['gmail_search', 'gmail_read', 'gmail_unanswered_senders', 'gmail_outbox_files'];
    const WRITE = ['gmail_trash_senders', 'gmail_untrash', 'gmail_send_reply', 'gmail_send_new'];
    for (const tool of READ) expect(server.tools![tool]).toEqual({ effect: 'read', approval: 'auto' });
    for (const tool of WRITE) expect(server.tools![tool]).toEqual({ effect: 'write', approval: 'prompt' });
    // Nothing else is allowed through, and the revision moved with the tool set.
    expect(Object.keys(server.tools!).sort()).toEqual([...READ, ...WRITE].sort());
    expect(policy.revision).toBe('gmail-tools-2');
  });

  it('creates the outbox folder owner-only, and a folder that cannot be made never fails ensure', async () => {
    connect(MODIFY);
    const folder = process.env.AMADEUS_GMAIL_OUTBOX!;
    await connector.ensure({ activate: true });
    expect(statSync(folder).mode & 0o777).toBe(0o700);

    rmSync(folder, { recursive: true });
    writeFileSync(join(dir, 'blocker'), 'x');
    process.env.AMADEUS_GMAIL_OUTBOX = join(dir, 'blocker', 'Ekler'); // a file is in the way
    await expect(connector.ensure({ activate: true })).resolves.toBeUndefined();
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(true);
  });

  it('adds the new tools to an existing row that carries the old policy', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    await skills.update(GMAIL_TOOLS_SKILL_ID, {
      mcp_policy: { version: 1, revision: 'gmail-tools-1', servers: { stdio: { default: { effect: 'unknown', approval: 'prompt' }, tools: { gmail_search: { effect: 'read', approval: 'auto' } } } } },
    });
    await connector.ensure({ activate: false });
    const tools = skills.get(GMAIL_TOOLS_SKILL_ID).mcp_policy!.servers.stdio.tools!;
    expect(tools.gmail_send_new).toEqual({ effect: 'write', approval: 'prompt' });
    expect(tools.gmail_outbox_files).toEqual({ effect: 'read', approval: 'auto' });
  });

  it('is idempotent: a second run changes nothing and does not call the gateway', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    const before = skills.get(GMAIL_TOOLS_SKILL_ID);
    const calls = fetchMock.mock.calls.length;
    await connector.ensure({ activate: true });
    await connector.ensure({ activate: false });
    expect(skills.list().filter((s) => s.id === GMAIL_TOOLS_SKILL_ID)).toHaveLength(1);
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).updated_at).toEqual(before.updated_at);
    expect(fetchMock.mock.calls.length).toBe(calls);
  });

  it('repairs a moved path and a tampered policy, keeps agent assignments', async () => {
    connect(MODIFY);
    seedAgent(db, 'hera');
    await connector.ensure({ activate: true });
    await skills.assign('hera', GMAIL_TOOLS_SKILL_ID);
    await skills.update(GMAIL_TOOLS_SKILL_ID, {
      connection: { transport: 'stdio', command: '/old/node', args: ['/old/repo/main.js'] },
      mcp_policy: { version: 1, revision: 'x', servers: { stdio: { default: { effect: 'unknown', approval: 'prompt' }, tools: { gmail_send_reply: { effect: 'read', approval: 'auto' } } } } },
    });
    await connector.ensure({ activate: false });
    const row = skills.get(GMAIL_TOOLS_SKILL_ID);
    expect((row.connection as { command: string }).command).toBe(process.execPath);
    expect(row.mcp_policy!.servers.stdio.tools!.gmail_send_reply).toEqual({ effect: 'write', approval: 'prompt' });
    expect(skills.listForAgent('hera').map((s) => s.id)).toEqual([GMAIL_TOOLS_SKILL_ID]);
  });

  it('boot ensure keeps a deliberately disabled row disabled; connect re-enables it', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    await skills.update(GMAIL_TOOLS_SKILL_ID, { active: false });
    await connector.ensure({ activate: false });
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(false);
    await connector.ensure({ activate: true });
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(true);
  });

  it('does not re-create a row the user deleted during this token, but does after a new connect', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    expect(JSON.parse(readFileSync(join(dir, 'token.json'), 'utf8')).tools_row_created).toBe(true);
    await skills.remove(GMAIL_TOOLS_SKILL_ID);
    await connector.ensure({ activate: false });
    expect(skills.find(GMAIL_TOOLS_SKILL_ID)).toBeNull();
    connect(MODIFY); // a new connect writes a fresh token without the marker
    await connector.ensure({ activate: true });
    expect(skills.find(GMAIL_TOOLS_SKILL_ID)).not.toBeNull();
  });

  it('disconnect deactivates, connect activates (through the auth service events)', async () => {
    connect(MODIFY);
    await connector.ensure({ activate: true });
    gmail.disconnect();
    await settle();
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(false);
    connect(MODIFY);
    await connector.ensure({ activate: true });
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(true);
  });

  it('survives a gateway that is down', async () => {
    fetchMock.mockRejectedValue(new Error('ECONNREFUSED'));
    connect(MODIFY);
    await expect(connector.ensure({ activate: true })).resolves.toBeUndefined();
    expect(skills.get(GMAIL_TOOLS_SKILL_ID)).toMatchObject({ gateway_synced: false, active: true });
    gmail.disconnect();
    await settle();
    expect(skills.get(GMAIL_TOOLS_SKILL_ID).active).toBe(false);
  });
});

const settle = () => new Promise((resolve) => setTimeout(resolve, 20));

function seedAgent(db: DrizzleDb, id: string): void {
  const now = new Date();
  db.insert(agents)
    .values({ id, name: id, persona: 'p', task: 't', brand: 'claude', gateway_synced: false, created_at: now, updated_at: now })
    .run();
}
