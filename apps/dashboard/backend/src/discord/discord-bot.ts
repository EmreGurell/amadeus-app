import { Controller, Get, Injectable } from '@nestjs/common';
import { Module } from '@nestjs/common';
import { existsSync, readFileSync } from 'node:fs';
import { homedir } from 'node:os';
import { join } from 'node:path';

export const DISCORD_ACCOUNT_ID = 'discord-account';
const DISCORD_API = 'https://discord.com/api/v10';
const DISCORD_MESSAGE_LIMIT = 2000;

export function isDiscordChannelId(value: string): boolean {
  return /^\d{15,22}$/.test(value);
}

export function discordTokenPath(): string {
  return (
    process.env.AMADEUS_DISCORD_TOKEN_PATH ||
    join(homedir(), '.amadeus', 'secrets', 'discord-bot-token')
  );
}

export function readDiscordToken(path = discordTokenPath()): string | null {
  if (!existsSync(path)) return null;
  try {
    const raw = readFileSync(path, 'utf8').trim();
    if (!raw) return null;
    if (raw.startsWith('{')) {
      const parsed = JSON.parse(raw) as { token?: unknown };
      return typeof parsed.token === 'string' && parsed.token.trim()
        ? parsed.token.trim()
        : null;
    }
    return raw;
  } catch {
    return null;
  }
}

@Injectable()
export class DiscordBotService {
  isConnected(): boolean {
    return readDiscordToken() !== null;
  }

  async send(channelId: string, content: string): Promise<string | null> {
    const token = readDiscordToken();
    if (!token) return 'Discord bot token yok';
    if (!isDiscordChannelId(channelId)) return 'Discord kanal kimliği geçersiz';
    const text = content.trim().slice(0, DISCORD_MESSAGE_LIMIT) || 'Rutin sonucu boş.';
    try {
      const response = await fetch(`${DISCORD_API}/channels/${channelId}/messages`, {
        method: 'POST',
        headers: {
          Authorization: `Bot ${token}`,
          'Content-Type': 'application/json',
        },
        body: JSON.stringify({ content: text }),
      });
      if (response.ok) return null;
      if (response.status === 401) return 'Discord bot token geçersiz';
      if (response.status === 403) return 'Discord kanalına yazma izni yok';
      if (response.status === 404) return 'Discord kanalı bulunamadı';
      return 'Discord mesajı gitmedi';
    } catch {
      return 'Discord mesajı gitmedi';
    }
  }
}

@Controller('discord')
export class DiscordBotController {
  constructor(private readonly discord: DiscordBotService) {}

  @Get('status')
  status(): { connected: boolean } {
    return { connected: this.discord.isConnected() };
  }
}

@Module({
  controllers: [DiscordBotController],
  providers: [DiscordBotService],
  exports: [DiscordBotService],
})
export class DiscordBotModule {}
