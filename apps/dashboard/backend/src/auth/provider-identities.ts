import { ConflictException, NotFoundException } from '@nestjs/common';
import { and, eq } from 'drizzle-orm';
import type { DrizzleDb } from '../db/client';
import { userIdentities, users } from '../db/schema';
import { NO_PASSWORD } from './auth.service';

// Shared by every sign-in provider: one external account per provider per
// user, and one local user per external account.

export interface ProviderAccount {
  subject: string;
  handle: string | null;
}

export function linkedUserId(
  db: DrizzleDb,
  provider: string,
  subject: string,
): string | undefined {
  return db
    .select({ user_id: userIdentities.user_id })
    .from(userIdentities)
    .where(
      and(
        eq(userIdentities.provider, provider),
        eq(userIdentities.subject, subject),
      ),
    )
    .get()?.user_id;
}

// Linking again replaces the user's previous account for that provider.
export function linkIdentity(
  db: DrizzleDb,
  userId: string,
  provider: string,
  account: ProviderAccount,
  now: Date,
): 'linked' | 'linked_elsewhere' {
  const owner = linkedUserId(db, provider, account.subject);
  if (owner) return owner === userId ? 'linked' : 'linked_elsewhere';
  db.transaction((tx) => {
    tx.delete(userIdentities)
      .where(
        and(
          eq(userIdentities.user_id, userId),
          eq(userIdentities.provider, provider),
        ),
      )
      .run();
    tx.insert(userIdentities)
      .values({ provider, ...account, user_id: userId, created_at: now })
      .run();
  });
  return 'linked';
}

// Keeps the account reachable: the last sign-in method cannot be removed.
// Returns false when nothing was linked for that provider.
export function unlinkIdentity(
  db: DrizzleDb,
  userId: string,
  provider: string,
): boolean {
  const user = db.select().from(users).where(eq(users.id, userId)).get();
  if (!user) throw new NotFoundException('Kullanıcı bulunamadı');
  const identities = db
    .select()
    .from(userIdentities)
    .where(eq(userIdentities.user_id, userId))
    .all();
  if (!identities.some((row) => row.provider === provider)) return false;
  if (user.password_hash === NO_PASSWORD && identities.length <= 1) {
    throw new ConflictException(
      'Önce bir parola belirleyin; aksi halde hesaba giriş yolu kalmaz',
    );
  }
  db.delete(userIdentities)
    .where(
      and(
        eq(userIdentities.user_id, userId),
        eq(userIdentities.provider, provider),
      ),
    )
    .run();
  return true;
}

// A starting point the user edits before confirming; it follows the same
// rule as AuthService (2-32 chars: a-z 0-9 . _ -, starting alphanumeric).
export function suggestUsername(handle: string | null): string {
  const cleaned = (handle ?? '')
    .toLowerCase()
    .replace(/[^a-z0-9._-]+/g, '-')
    .replace(/^[^a-z0-9]+/, '')
    .slice(0, 32)
    .replace(/[._-]+$/, '');
  return cleaned.length >= 2 ? cleaned : 'amadeus';
}
