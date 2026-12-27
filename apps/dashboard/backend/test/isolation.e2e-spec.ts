import { homedir } from 'node:os';
import { relative, isAbsolute } from 'node:path';

// The test run must never read or write the user's real secrets, nor reach a
// notification server (H7.3b-1 review).
const outside = (dir: string, parent: string) => {
  const rel = relative(parent, dir);
  return rel.startsWith('..') || isAbsolute(rel);
};

describe('test isolation', () => {
  it('resolves the secrets directory outside the home directory', () => {
    const dir = process.env.AMADEUS_SECRETS_DIR;
    expect(dir).toBeTruthy();
    expect(outside(dir as string, homedir())).toBe(true);
  });

  it.each([
    'AMADEUS_DISCORD_TOKEN_PATH',
    'AMADEUS_LOCAL_OWNER_KEY_PATH',
    'AMADEUS_GMAIL_CLIENT_PATH',
    'AMADEUS_GMAIL_TOKEN_PATH',
  ])('%s points outside the home directory', (name) => {
    expect(outside(process.env[name] as string, homedir())).toBe(true);
  });

  it('carries no push channel configuration from the shell', () => {
    for (const name of Object.keys(process.env)) {
      expect(name).not.toMatch(/^AMADEUS_APNS_/);
    }
  });

  it('refuses a real call to Apple or Telegram', async () => {
    await expect(
      fetch('https://api.telegram.org/bot1/sendMessage'),
    ).rejects.toThrow();
  });
});
