// Prints the AMADEUS_OWNER_PASSWORD_HASH value for a password read from stdin
// (never argv, so it stays out of shell history and process listings):
//   printf '%s' 'the password' | node dist/cli/hash-password
//   docker compose run --rm -T backend node dist/cli/hash-password < password.txt
import { hashPassword } from '../auth/auth.service';

const MIN_LENGTH = 12;
const MAX_LENGTH = 256;

export function hashFromInput(input: string): string {
  const password = input.replace(/\r?\n$/, '');
  if (password.length < MIN_LENGTH || password.length > MAX_LENGTH) {
    throw new Error(`Password must be ${MIN_LENGTH}-${MAX_LENGTH} characters`);
  }
  return hashPassword(password);
}

if (require.main === module) {
  const chunks: Buffer[] = [];
  process.stdin.on('data', (chunk: Buffer) => chunks.push(chunk));
  process.stdin.on('end', () => {
    try {
      process.stdout.write(
        `${hashFromInput(Buffer.concat(chunks).toString('utf8'))}\n`,
      );
    } catch (error) {
      process.stderr.write(`${(error as Error).message}\n`);
      process.exitCode = 1;
    }
  });
}
