import 'reflect-metadata';
import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { resolveDbPath } from '../db/client';
import * as schema from '../db/schema';
import { AuditService } from './audit.service';
import { AuthService } from './auth.service';
import { readHiddenPassword } from './hidden-password';

export async function createAccountCli(args: string[]): Promise<void> {
  if (args.length !== 1 || !/^[a-z0-9][a-z0-9._-]{1,31}$/i.test(args[0])) {
    throw new Error(
      'Kullanım: npm run auth:create-account -- <username> (şifre argüman olarak verilmez)',
    );
  }
  if (!process.stdin.isTTY || !process.stdout.isTTY) {
    throw new Error(
      'Şifre yalnızca etkileşimli bir TTY üzerinden girilebilir.',
    );
  }
  // Like recovery, use only an existing local DB; no HTTP, migration or seeding.
  const sqlite = new Database(resolveDbPath(), { fileMustExist: true });
  try {
    const db = drizzle(sqlite, { schema });
    const auth = new AuthService(db, new AuditService(db));
    if (!auth.setupRequired()) {
      throw new Error('Kurulum zaten yapılmış; yeni hesap oluşturulamaz.');
    }
    const password = await readHiddenPassword('Şifre (12-256 karakter): ');
    const repeat = await readHiddenPassword('Şifre tekrar: ');
    if (password !== repeat) throw new Error('Şifreler eşleşmiyor.');
    // Serialize offline setup attempts and recheck after the password prompt.
    // Reuse setup's validation and hashing; no session is created.
    sqlite
      .transaction(() => {
        auth.createAccount({ username: args[0], password });
      })
      .immediate();
    process.stdout.write('İlk hesap oluşturuldu; giriş yapabilirsiniz.\n');
  } finally {
    sqlite.close();
  }
}

if (require.main === module) {
  createAccountCli(process.argv.slice(2)).catch(() => {
    // Never print driver errors, paths or supplied arguments/passwords.
    process.stderr.write(
      'Hesap oluşturulamadı. Yerel veritabanını, kullanıcı adını ve TTY girişini kontrol edin; hesap bulunmamalı ve eşleşen 12-256 karakterlik şifre girilmelidir. Kullanım: npm run auth:create-account -- <username>\n',
    );
    process.exitCode = 1;
  });
}
