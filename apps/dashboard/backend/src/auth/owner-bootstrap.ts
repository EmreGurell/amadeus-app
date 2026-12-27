import { Logger } from '@nestjs/common';
import type { AuthService } from './auth.service';

type OwnerEnv = {
  AMADEUS_OWNER_USERNAME?: string;
  AMADEUS_OWNER_PASSWORD_HASH?: string;
  AMADEUS_OWNER_PASSWORD?: string;
};

// Seeds the first account of a remote server from AMADEUS_OWNER_* before the
// listen host is chosen, so an exposed server never starts ownerless. A half
// declared owner fails the boot instead of being silently ignored.
export function bootstrapOwnerFromEnv(
  auth: Pick<AuthService, 'bootstrapOwner'>,
  env: OwnerEnv,
  now = new Date(),
): 'created' | 'exists' | 'unset' {
  const username = env.AMADEUS_OWNER_USERNAME?.trim() ?? '';
  const passwordHash = env.AMADEUS_OWNER_PASSWORD_HASH?.trim() ?? '';
  const password = env.AMADEUS_OWNER_PASSWORD ?? '';
  if (!username && !passwordHash && !password) return 'unset';
  if (!username) {
    throw new Error(
      'AMADEUS_OWNER_PASSWORD_HASH or AMADEUS_OWNER_PASSWORD is set without AMADEUS_OWNER_USERNAME',
    );
  }
  if (Boolean(passwordHash) === Boolean(password)) {
    throw new Error(
      'Set exactly one of AMADEUS_OWNER_PASSWORD_HASH (preferred; node dist/cli/hash-password) or AMADEUS_OWNER_PASSWORD',
    );
  }
  let result: 'created' | 'exists';
  try {
    result = auth.bootstrapOwner(
      username,
      passwordHash ? { passwordHash } : { password },
      now,
    );
  } catch (error) {
    // Validation errors are user-facing HTTP exceptions; at boot they name the
    // variable instead.
    const reason = error instanceof Error ? error.message : String(error);
    throw new Error(`AMADEUS_OWNER_* rejected: ${reason}`);
  }
  if (result === 'created') {
    Logger.log('Owner account created from AMADEUS_OWNER_*', 'Bootstrap');
  } else {
    Logger.log(
      'AMADEUS_OWNER_* ignored: an account already exists (change the password in Settings)',
      'Bootstrap',
    );
  }
  if (password) {
    Logger.warn(
      'AMADEUS_OWNER_PASSWORD holds a plaintext password; prefer AMADEUS_OWNER_PASSWORD_HASH',
      'Bootstrap',
    );
  }
  return result;
}
