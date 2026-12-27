import { mkdtempSync, readdirSync, rmSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { SkillSecretsService } from './skill-secrets.service';

describe('SkillSecretsService', () => {
  let dir: string;
  let previousSecretsDir: string | undefined;
  let service: SkillSecretsService;

  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'amadeus-skill-secrets-unit-'));
    previousSecretsDir = process.env.AMADEUS_SECRETS_DIR;
    process.env.AMADEUS_SECRETS_DIR = dir;
    service = new SkillSecretsService();
  });

  afterEach(() => {
    rmSync(dir, { recursive: true, force: true });
    process.env.AMADEUS_SECRETS_DIR = previousSecretsDir;
  });

  it('redactConnection replaces a stdio env value with a $SECRET: placeholder', () => {
    const redacted = service.redactConnection('sk1', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: 'raw-value' },
    });

    expect(redacted).toEqual({
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: '$SECRET:API_KEY' },
    });
  });

  it('resolveConnection round-trips a redacted connection back to the real value', () => {
    const redacted = service.redactConnection('sk1', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: 'raw-value' },
    }) as { env: Record<string, string> };

    const resolved = service.resolveConnection('sk1', redacted) as {
      env: Record<string, string>;
    };

    expect(resolved.env.API_KEY).toBe('raw-value');
  });

  it('redactConnection leaves an already-placeholder value untouched (no re-write)', () => {
    const redacted = service.redactConnection('sk1', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: '$SECRET:API_KEY' },
    });

    expect(redacted).toEqual({
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: '$SECRET:API_KEY' },
    });
    // No file was created for a value that was already a placeholder with
    // nothing real to store.
    expect(readdirSync(dir)).toHaveLength(0);
  });

  it('redactConnection/resolveConnection handle the http bearer_token_env field', () => {
    const redacted = service.redactConnection('sk2', {
      transport: 'http',
      url: 'https://example.com',
      bearer_token_env: 'raw-token',
    }) as { bearer_token_env: string };

    expect(redacted.bearer_token_env).toBe('$SECRET:bearer_token');

    const resolved = service.resolveConnection('sk2', redacted) as {
      bearer_token_env: string;
    };
    expect(resolved.bearer_token_env).toBe('raw-token');
  });

  it('deleteAll removes every secret file for a skill and leaves others untouched', () => {
    service.redactConnection('ska', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: 'a-secret', OTHER: 'b-secret' },
    });
    service.redactConnection('skb', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: 'unrelated-secret' },
    });

    service.deleteAll('ska');

    const remaining = readdirSync(dir);
    expect(remaining).toEqual(['skill-skb-API_KEY.txt']);
  });

  it('writes secret files with owner-only (0600) permissions', () => {
    service.redactConnection('sk1', {
      transport: 'stdio',
      command: 'npx',
      env: { API_KEY: 'raw-value' },
    });

    const mode = statSync(join(dir, 'skill-sk1-API_KEY.txt')).mode & 0o777;
    expect(mode).toBe(0o600);
  });

  it('passes through a non-object connection untouched', () => {
    expect(service.redactConnection('sk1', null)).toBeNull();
    expect(service.resolveConnection('sk1', undefined)).toBeUndefined();
  });
});
