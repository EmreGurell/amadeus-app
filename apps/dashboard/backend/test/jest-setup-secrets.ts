import { mkdtempSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';

// Shared by the unit and the e2e Jest runs. Secrets (Telegram bot, skills,
// Discord, the local owner key, Gmail) resolve into a fresh empty temp dir per
// test file, so a run never reads the user's real ~/.amadeus and an
// installed Telegram channel cannot make a test send a message. Specs that set
// their own AMADEUS_SECRETS_DIR keep working (they overwrite it).
const dir = mkdtempSync(join(tmpdir(), 'amadeus-test-secrets-'));
process.env.AMADEUS_SECRETS_DIR = dir;
process.env.AMADEUS_DISCORD_TOKEN_PATH = join(dir, 'discord-bot-token');
process.env.AMADEUS_LOCAL_OWNER_KEY_PATH = join(dir, 'local-owner.key');
process.env.AMADEUS_GMAIL_CLIENT_PATH = join(dir, 'gmail-oauth-client.json');
process.env.AMADEUS_GMAIL_TOKEN_PATH = join(dir, 'gmail-token.json');

// No APNs sender from the developer's shell, and no real push host reachable
// through fetch (the APNs sender uses http2 and is off without these).
for (const name of Object.keys(process.env)) {
  if (name.startsWith('AMADEUS_APNS_')) delete process.env[name];
}
const realFetch = globalThis.fetch;
globalThis.fetch = ((input: Parameters<typeof fetch>[0], init?: RequestInit) => {
  const url =
    typeof input === 'string'
      ? input
      : input instanceof URL
        ? input.href
        : input.url;
  if (/^https:\/\/(api\.telegram\.org|api(\.sandbox)?\.push\.apple\.com)\b/.test(url)) {
    return Promise.reject(new Error('real notification host blocked in tests'));
  }
  return realFetch(input, init);
}) as typeof fetch;
