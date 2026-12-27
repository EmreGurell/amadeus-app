import 'reflect-metadata';
import Database from 'better-sqlite3';
import { drizzle } from 'drizzle-orm/better-sqlite3';
import { resolveDbPath } from '../db/client';
import * as schema from '../db/schema';
import { AuditService } from './audit.service';
import { AuthService } from './auth.service';
import { readHiddenPassword } from './hidden-password';

export async function resetPasswordCli(args: string[]): Promise<void> {
  if (args.length !== 1 || !/^[a-z0-9][a-z0-9._-]{1,31}$/i.test(args[0])) {
    throw new Error(
      'Kullanım: npm run auth:reset-password -- <username> (şifre argüman olarak verilmez)',
    );
  }
  if (!process.stdin.isTTY || !process.stdout.isTTY) {
    throw new Error(
      'Şifre yalnızca etkileşimli bir TTY üzerinden girilebilir.',
    );
  }
  // Open an existing local file, with no server, migrations or seeding.
  const sqlite = new Database(resolveDbPath(), { fileMustExist: true });
  try {
    const password = await readHiddenPassword('Yeni şifre (12-256 karakter): ');
    const repeat = await readHiddenPassword('Yeni şifre tekrar: ');
    if (password !== repeat) throw new Error('Şifreler eşleşmiyor.');
    const db = drizzle(sqlite, { schema });
    new AuthService(db, new AuditService(db)).resetPassword(args[0], password);
    process.stdout.write(
      'Şifre sıfırlandı; kullanıcının tüm oturumları iptal edildi.\n',
    );
  } finally {
    sqlite.close();
  }
}

if (require.main === module) {
  resetPasswordCli(process.argv.slice(2)).catch(() => {
    // Never print driver errors, paths or supplied arguments/passwords.
    process.stderr.write(
      'Şifre sıfırlanamadı. Yerel veritabanını, kullanıcı adını ve TTY girişini kontrol edin; eşleşen 12-256 karakterlik şifre girin. Kullanım: npm run auth:reset-password -- <username>\n',
    );
    process.exitCode = 1;
  });
}
