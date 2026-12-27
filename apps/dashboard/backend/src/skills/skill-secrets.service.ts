import { Injectable } from '@nestjs/common';
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, unlinkSync, writeFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';

// SECRET_PREFIX marks a connection field's value as a reference, not real
// material - matches the wire shape documented in the Amadeus#13 spec's
// "MCP config şeması" section ($SECRET:<key>). A value without this prefix
// is treated as raw secret material that needs redacting on write.
const SECRET_PREFIX = '$SECRET:';

// resolveSecretsDir follows the same homedir()-based, env-overridable
// convention db/client.ts already uses for the SQLite DB path
// (AMADEUS_DASHBOARD_DB_PATH) - not the amadeus repo's dev-only top-level
// `.secrets/` (that one holds human-managed static keys like the GitHub
// OAuth client secret; this one is written/rotated by the app at runtime,
// and the app's state home is ~/.amadeus, not "wherever the repo happens
// to be checked out" - the packaged Electron build has no repo checkout
// at all).
function resolveSecretsDir(): string {
  const override = process.env.AMADEUS_SECRETS_DIR;
  const dir = override || join(homedir(), '.amadeus', 'secrets');
  if (!existsSync(dir)) mkdirSync(dir, { recursive: true, mode: 0o700 });
  return dir;
}

function secretPath(skillId: string, key: string): string {
  // skillId/key both come from server-controlled values (skillId is our own
  // generated id; key is a fixed set of field names below, never raw user
  // input) - path traversal isn't reachable here, but keep the filename
  // shape strict anyway.
  const safeSkillId = skillId.replace(/[^a-zA-Z0-9_-]/g, '_');
  const safeKey = key.replace(/[^a-zA-Z0-9_-]/g, '_');
  return join(resolveSecretsDir(), `skill-${safeSkillId}-${safeKey}.txt`);
}

@Injectable()
export class SkillSecretsService {
  // redactConnection walks the fixed set of secret-bearing fields (stdio's
  // `env` map, http's `bearer_token_env`), writes any value that isn't
  // already a $SECRET: placeholder to a local file (0600), and returns a
  // new connection object with those values replaced by placeholders - the
  // shape SkillsService persists to the DB. Values already prefixed with
  // $SECRET: pass through untouched (an update that didn't change a secret
  // field re-sends the placeholder GET returned, not the raw value - that
  // must not overwrite the real file with the literal placeholder string).
  redactConnection(skillId: string, connection: unknown): unknown {
    if (!connection || typeof connection !== 'object') return connection;
    const conn = { ...(connection as Record<string, unknown>) };

    if (conn.transport === 'stdio' && conn.env && typeof conn.env === 'object') {
      const env = { ...(conn.env as Record<string, unknown>) };
      for (const [key, value] of Object.entries(env)) {
        if (typeof value === 'string' && !value.startsWith(SECRET_PREFIX)) {
          this.write(skillId, key, value);
          env[key] = `${SECRET_PREFIX}${key}`;
        }
      }
      conn.env = env;
    }

    if (conn.transport === 'http' && typeof conn.bearer_token_env === 'string') {
      const value = conn.bearer_token_env;
      if (!value.startsWith(SECRET_PREFIX)) {
        this.write(skillId, 'bearer_token', value);
        conn.bearer_token_env = `${SECRET_PREFIX}bearer_token`;
      }
    }

    return conn;
  }

  // resolveConnection is redactConnection's inverse: replaces $SECRET:<key>
  // placeholders with the real value read back off disk. Used when building
  // the body pushed to the gateway (SkillsService.skillPushBody) - the
  // gateway needs real material to materialize a working --mcp-config/
  // profile TOML immediately, it never talks to this DB or this file store
  // directly.
  resolveConnection(skillId: string, connection: unknown): unknown {
    if (!connection || typeof connection !== 'object') return connection;
    const conn = { ...(connection as Record<string, unknown>) };

    if (conn.transport === 'stdio' && conn.env && typeof conn.env === 'object') {
      const env = { ...(conn.env as Record<string, unknown>) };
      for (const [key, value] of Object.entries(env)) {
        if (typeof value === 'string' && value.startsWith(SECRET_PREFIX)) {
          env[key] = this.read(skillId, value.slice(SECRET_PREFIX.length));
        }
      }
      conn.env = env;
    }

    if (
      conn.transport === 'http' &&
      typeof conn.bearer_token_env === 'string' &&
      conn.bearer_token_env.startsWith(SECRET_PREFIX)
    ) {
      conn.bearer_token_env = this.read(
        skillId,
        conn.bearer_token_env.slice(SECRET_PREFIX.length),
      );
    }

    return conn;
  }

  // deleteAll removes every secret file for a skill (glob on the
  // `skill-<id>-` prefix, since keys are dynamic env var names, not a fixed
  // list) - called from SkillsService.remove().
  deleteAll(skillId: string): void {
    const dir = resolveSecretsDir();
    const safeSkillId = skillId.replace(/[^a-zA-Z0-9_-]/g, '_');
    const prefix = `skill-${safeSkillId}-`;
    for (const entry of readdirSync(dir)) {
      if (entry.startsWith(prefix)) unlinkSync(join(dir, entry));
    }
  }

  // deleteKey drops one secret a replaced connection no longer uses.
  deleteKey(skillId: string, key: string): void {
    rmSync(secretPath(skillId, key), { force: true });
  }

  private write(skillId: string, key: string, value: string): void {
    writeFileSync(secretPath(skillId, key), value, { mode: 0o600 });
  }

  private read(skillId: string, key: string): string {
    return readFileSync(secretPath(skillId, key), 'utf8');
  }
}
