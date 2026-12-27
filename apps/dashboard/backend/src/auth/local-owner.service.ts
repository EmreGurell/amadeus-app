import {
  Inject,
  Injectable,
  Logger,
  OnApplicationBootstrap,
  UnauthorizedException,
} from '@nestjs/common';
import { randomBytes, timingSafeEqual } from 'node:crypto';
import {
  chmodSync,
  mkdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import { homedir } from 'node:os';
import { dirname, join } from 'node:path';
import { DB } from '../db/database.module';
import type { DrizzleDb } from '../db/client';
import { AuthService, type SessionView } from './auth.service';

// M10-113 (Hermes model): on this Mac the desktop app signs in to its own
// backend without a login screen. The backend keeps a random owner key in a
// file only this OS user can read; the app presents it over a direct
// loopback request and gets a normal user session. Same trust boundary as
// Hermes' injected loopback token: the same OS user, on this machine.

export const LOCAL_OWNER_KEY_PATH = 'LOCAL_OWNER_KEY_PATH';
const KEY_BYTES = 32;
const DEFAULT_OWNER_USERNAME = 'amadeus';

export function defaultLocalOwnerKeyPath(): string {
  return (
    process.env.AMADEUS_LOCAL_OWNER_KEY_PATH ||
    join(homedir(), '.amadeus', 'secrets', 'local-owner.key')
  );
}

@Injectable()
export class LocalOwnerService implements OnApplicationBootstrap {
  private readonly logger = new Logger(LocalOwnerService.name);
  private key: Buffer | null = null;

  constructor(
    @Inject(DB) private readonly db: DrizzleDb,
    private readonly auth: AuthService,
    @Inject(LOCAL_OWNER_KEY_PATH) private readonly keyPath: string,
  ) {}

  // The desktop app reads the key file before its first request, so it must
  // exist once the backend is up. Tests never touch the real home directory.
  onApplicationBootstrap(): void {
    if (process.env.NODE_ENV === 'test') return;
    try {
      this.ownerKey();
    } catch {
      this.logger.warn('local owner key could not be prepared');
    }
  }

  // Creates the key file on first use (0600 in a 0700 directory) and keeps
  // an existing one, so the app and backend can restart independently.
  ownerKey(): Buffer {
    if (this.key) return this.key;
    let raw: string | undefined;
    try {
      raw = readFileSync(this.keyPath, 'utf8').trim();
    } catch {
      raw = undefined;
    }
    if (!raw || !/^[A-Za-z0-9_-]{43}$/.test(raw)) {
      raw = randomBytes(KEY_BYTES).toString('base64url');
      mkdirSync(dirname(this.keyPath), { recursive: true, mode: 0o700 });
      writeFileSync(this.keyPath, `${raw}\n`, { mode: 0o600 });
      this.logger.log('local owner key created');
    }
    // A pre-existing file with loose permissions is tightened, not trusted as is.
    if ((statSync(this.keyPath).mode & 0o077) !== 0) {
      chmodSync(this.keyPath, 0o600);
    }
    this.key = Buffer.from(raw);
    return this.key;
  }

  // The caller has already checked for a direct loopback request.
  session(
    presented: unknown,
    label: string | undefined,
    now = new Date(),
  ): SessionView {
    const expected = this.ownerKey();
    const given = Buffer.from(typeof presented === 'string' ? presented : '');
    if (given.length !== expected.length || !timingSafeEqual(given, expected)) {
      throw new UnauthorizedException('Yerel sahip anahtarı geçersiz');
    }
    const ownerId = this.auth.ownerId();
    if (ownerId) {
      const session = this.auth.loginAsUser(ownerId, label, now, 'local-owner');
      if (session) return session;
    }
    // First run: the owner account is created without a password and a
    // neutral name (never the macOS account, which can be a real name on a
    // screen recording); the user can rename it in Settings.
    const session = this.auth.setupWithoutPassword(
      DEFAULT_OWNER_USERNAME,
      label,
      now,
    );
    this.logger.log(`local owner account created (${session.user.id})`);
    return session;
  }
}
