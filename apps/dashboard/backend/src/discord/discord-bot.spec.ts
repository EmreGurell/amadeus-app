import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { DiscordBotService, isDiscordChannelId, readDiscordToken } from './discord-bot';

describe('DiscordBotService', () => {
  const dir = mkdtempSync(join(tmpdir(), 'amadeus-discord-'));
  const tokenFile = join(dir, 'token');
  const previous = process.env.AMADEUS_DISCORD_TOKEN_PATH;

  beforeAll(() => {
    process.env.AMADEUS_DISCORD_TOKEN_PATH = tokenFile;
  });

  afterAll(() => {
    if (previous === undefined) delete process.env.AMADEUS_DISCORD_TOKEN_PATH;
    else process.env.AMADEUS_DISCORD_TOKEN_PATH = previous;
    rmSync(dir, { recursive: true, force: true });
  });

  it('rejects a channel id that is not a snowflake', () => {
    expect(isDiscordChannelId('123')).toBe(false);
    expect(isDiscordChannelId('123456789012345678')).toBe(true);
  });

  it('reads a raw token and does not treat it as connected when blank', () => {
    writeFileSync(tokenFile, '   \n');
    expect(readDiscordToken()).toBeNull();
    writeFileSync(tokenFile, 'bot-token-value\n');
    expect(readDiscordToken()).toBe('bot-token-value');
  });

  it('posts the result and hides the token when Discord refuses', async () => {
    writeFileSync(tokenFile, 'bot-token-value');
    const fetchMock = jest.spyOn(global, 'fetch').mockResolvedValue(new Response('', { status: 403 }));
    const error = await new DiscordBotService().send('123456789012345678', 'özet');
    expect(error).toBe('Discord kanalına yazma izni yok');
    const [, init] = fetchMock.mock.calls[0];
    expect(String(init?.headers && (init.headers as Record<string, string>).Authorization)).toContain(
      'bot-token-value',
    );
    expect(error).not.toContain('bot-token-value');
    fetchMock.mockRestore();
  });
});
