import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { FakeGmail } from '../../../test/fake-gmail';
import { GmailClient } from './gmail-client';
import { handleLine } from './server';
import { TOOLS } from './tools';

const client = new GmailClient(1);
const rpc = async (message: unknown) => JSON.parse((await handleLine(JSON.stringify(message), client)) as string);

describe('JSON-RPC layer', () => {
  it('initialize echoes a supported protocol version and falls back otherwise', async () => {
    const a = await rpc({ jsonrpc: '2.0', id: 1, method: 'initialize', params: { protocolVersion: '2024-11-05' } });
    expect(a.result.protocolVersion).toBe('2024-11-05');
    expect(a.result.capabilities).toEqual({ tools: {} });
    const b = await rpc({ jsonrpc: '2.0', id: 2, method: 'initialize', params: { protocolVersion: '1999-01-01' } });
    expect(b.result.protocolVersion).toBe('2025-06-18');
  });

  it('answers ping and stays silent for notifications', async () => {
    expect((await rpc({ jsonrpc: '2.0', id: 'p', method: 'ping' })).result).toEqual({});
    expect(await handleLine(JSON.stringify({ jsonrpc: '2.0', method: 'notifications/initialized' }), client)).toBeNull();
    expect(await handleLine(JSON.stringify({ jsonrpc: '2.0', method: 'nope/unknown' }), client)).toBeNull();
  });

  it('lists every tool with annotations and a closed schema', async () => {
    const out = await rpc({ jsonrpc: '2.0', id: 3, method: 'tools/list' });
    expect(out.result.tools.map((t: any) => t.name)).toEqual([
      'gmail_search', 'gmail_read', 'gmail_unanswered_senders', 'gmail_outbox_files', 'gmail_trash_senders', 'gmail_untrash',
      'gmail_send_reply', 'gmail_send_new',
    ]);
    for (const tool of out.result.tools) {
      expect(typeof tool.annotations.readOnlyHint).toBe('boolean');
      expect(typeof tool.annotations.destructiveHint).toBe('boolean');
      expect(tool.inputSchema.additionalProperties).toBe(false);
    }
    expect(TOOLS.filter((t) => t.annotations.readOnlyHint).map((t) => t.name)).toEqual(['gmail_search', 'gmail_read', 'gmail_unanswered_senders', 'gmail_outbox_files']);
  });

  it('returns -32601 for unknown methods, -32700 for garbage, -32600 for bad requests', async () => {
    expect((await rpc({ jsonrpc: '2.0', id: 4, method: 'resources/list' })).error.code).toBe(-32601);
    const parse = JSON.parse((await handleLine('{not json', client)) as string);
    expect(parse).toMatchObject({ id: null, error: { code: -32700 } });
    expect((await rpc([1, 2])).error.code).toBe(-32600);
    expect((await rpc({ jsonrpc: '1.0', id: 5, method: 'ping' })).error.code).toBe(-32600);
  });

  it('unknown tool is -32602; argument errors are isError results', async () => {
    expect((await rpc({ jsonrpc: '2.0', id: 6, method: 'tools/call', params: { name: 'gmail_delete_all' } })).error.code).toBe(-32602);
    const bad = await rpc({ jsonrpc: '2.0', id: 7, method: 'tools/call', params: { name: 'gmail_search', arguments: { query: 'a', junk: 1 } } });
    expect(bad.result.isError).toBe(true);
  });
});

describe('stdio process', () => {
  const fake = new FakeGmail();
  let dir: string;

  beforeAll(async () => {
    await fake.start();
    dir = mkdtempSync(join(tmpdir(), 'amadeus-gmail-spawn-'));
    writeFileSync(join(dir, 'client.json'), JSON.stringify({ client_id: 'id', client_secret: 'secret' }));
    writeFileSync(join(dir, 'token.json'), JSON.stringify({ refresh_token: 'r', scope: 'https://www.googleapis.com/auth/gmail.modify', created_at: 'now' }));
  });

  afterAll(async () => {
    await fake.stop();
    rmSync(dir, { recursive: true, force: true });
  });

  it('speaks newline-delimited JSON-RPC on stdout only and exits at end of input', async () => {
    fake.add({ from: 'Ann <ann@e.com>', subject: 'Selam' });
    const child = spawn(process.execPath, ['-r', 'ts-node/register/transpile-only', join(__dirname, 'main.ts')], {
      env: {
        PATH: process.env.PATH,
        AMADEUS_GMAIL_CLIENT_PATH: join(dir, 'client.json'),
        AMADEUS_GMAIL_TOKEN_PATH: join(dir, 'token.json'),
        AMADEUS_GMAIL_API_BASE: fake.baseUrl,
        AMADEUS_GMAIL_TOKEN_URL: `${fake.baseUrl}/token`,
      },
      stdio: ['pipe', 'pipe', 'pipe'],
    });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (d) => (stdout += d));
    child.stderr.on('data', (d) => (stderr += d));
    const closed = new Promise<number | null>((resolve) => child.on('close', resolve));
    for (const message of [
      { jsonrpc: '2.0', id: 1, method: 'initialize', params: { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 't', version: '0' } } },
      { jsonrpc: '2.0', method: 'notifications/initialized' },
      { jsonrpc: '2.0', id: 2, method: 'tools/list' },
      { jsonrpc: '2.0', id: 3, method: 'tools/call', params: { name: 'gmail_search', arguments: { query: 'Selam' } } },
    ]) child.stdin.write(`${JSON.stringify(message)}\n`);
    child.stdin.write('garbage\n');
    child.stdin.end();
    expect(await closed).toBe(0);

    const replies = stdout.trim().split('\n').map((line) => JSON.parse(line));
    expect(replies).toHaveLength(4);
    const byId = (id: unknown) => replies.find((r) => r.id === id);
    expect(byId(1).result.serverInfo.name).toBe('amadeus-gmail');
    expect(byId(2).result.tools).toHaveLength(8);
    expect(byId(3).result.content[0].text).toMatch(/<<<UNTRUSTED_EMAIL \w+>>>[\s\S]*"subject": "Selam"/);
    expect(byId(null).error.code).toBe(-32700);
    expect(stderr).not.toMatch(/ann@e\.com|Selam|access-/);
  }, 30_000);
});
