import { Injectable } from '@nestjs/common';
import { existsSync, mkdirSync, readFileSync, unlinkSync, writeFileSync } from 'node:fs';
import { defaultDataDir } from '../db/data-dir';
import { join } from 'node:path';

export interface StoredToken {
  access_token: string;
  token_type: string;
  scope: string;
  created_at: string;
}

// V1 shortcut (documented in the Faz 3 spec): no OS keychain, a 0600 local
// file - same pattern as the GitHub OAuth App client secret. Hardening
// (safeStorage / OS keychain) is out of scope for this slice.
//
// Resolved lazily (not as a module-level constant) so tests can override
// homedir() per-run instead of racing module import order.
function storeDir(): string {
  return defaultDataDir();
}
function storePath(): string {
  return join(storeDir(), 'github-token.json');
}

@Injectable()
export class TokenStoreService {
  save(token: StoredToken): void {
    mkdirSync(storeDir(), { recursive: true, mode: 0o700 });
    writeFileSync(storePath(), JSON.stringify(token, null, 2), { mode: 0o600 });
  }

  read(): StoredToken | null {
    if (!existsSync(storePath())) return null;
    return JSON.parse(readFileSync(storePath(), 'utf-8')) as StoredToken;
  }

  clear(): void {
    if (existsSync(storePath())) unlinkSync(storePath());
  }
}
