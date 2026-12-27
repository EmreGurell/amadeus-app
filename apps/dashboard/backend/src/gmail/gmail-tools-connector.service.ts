import { Injectable, Logger, OnApplicationBootstrap } from '@nestjs/common';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { isDeepStrictEqual } from 'node:util';
import { SkillSecretsService } from '../skills/skill-secrets.service';
import { SkillsService } from '../skills/skills.service';
import { GmailAuthService } from './gmail-auth.service';
import { ensureOutboxDir } from './mcp/outbox';

export const GMAIL_TOOLS_SKILL_ID = 'gmail-tools';

// mcp_policy servers are keyed by transport, not by a server name: the
// gateway binds one connection per skill and names its slot "stdio"
// (internal/mcpmediation/plan.go addSkill).
const POLICY_SERVER = 'stdio';
const READ_TOOLS = ['gmail_search', 'gmail_read', 'gmail_unanswered_senders', 'gmail_outbox_files'];
const WRITE_TOOLS = ['gmail_trash_senders', 'gmail_untrash', 'gmail_send_reply', 'gmail_send_new'];

export function gmailMcpEntryPath(): string {
  return join(__dirname, 'mcp', 'main.js');
}

function desiredConnection() {
  // The gateway starts a stdio server with PATH plus exactly these values
  // (internal/mcpclient/stdio.go), so HOME must be passed explicitly.
  const values: Record<string, string> = { HOME: homedir() };
  const passed: Record<string, string | undefined> = {
    AMADEUS_GMAIL_CLIENT_PATH: process.env.AMADEUS_GMAIL_CLIENT_PATH,
    AMADEUS_GMAIL_TOKEN_PATH: process.env.AMADEUS_GMAIL_TOKEN_PATH,
    AMADEUS_GMAIL_API_BASE: process.env.AMADEUS_GMAIL_API_BASE,
    AMADEUS_GMAIL_TOKEN_URL: process.env.AMADEUS_GMAIL_TOKEN_URL,
    AMADEUS_GMAIL_OUTBOX: process.env.AMADEUS_GMAIL_OUTBOX,
  };
  for (const [name, value] of Object.entries(passed)) if (value) values[name] = value;
  return { transport: 'stdio', command: process.execPath, args: [gmailMcpEntryPath()], env: values };
}

function desiredPolicy() {
  const tools: Record<string, { effect: string; approval: string }> = {};
  for (const name of READ_TOOLS) tools[name] = { effect: 'read', approval: 'auto' };
  for (const name of WRITE_TOOLS) tools[name] = { effect: 'write', approval: 'prompt' };
  return {
    version: 1,
    revision: 'gmail-tools-2',
    servers: { [POLICY_SERVER]: { default: { effect: 'unknown', approval: 'prompt' }, tools } },
  };
}

@Injectable()
export class GmailToolsConnectorService implements OnApplicationBootstrap {
  private readonly log = new Logger(GmailToolsConnectorService.name);

  constructor(
    private readonly gmail: GmailAuthService,
    private readonly skills: SkillsService,
    private readonly secrets: SkillSecretsService,
  ) {
    gmail.subscribe({
      connected: () => this.ensure({ activate: true }),
      disconnected: () => this.deactivate(),
    });
  }

  onApplicationBootstrap(): void {
    void this.ensure({ activate: false }).catch(() => this.log.warn('gmail-tools bağlayıcısı hazırlanamadı'));
  }

  // Makes sure the connector row exists and matches what this build ships.
  // Idempotent. A gateway that is down only leaves gateway_synced=false.
  async ensure(options: { activate: boolean }): Promise<void> {
    if (!this.gmail.canAct()) return;
    this.prepareOutbox();
    const existing = this.skills.find(GMAIL_TOOLS_SKILL_ID);
    if (!existing) {
      // Deleted by the user during this token's lifetime: leave it deleted.
      if (this.gmail.toolsRowCreated()) return;
      await this.skills.create(
        {
          name: 'Gmail',
          description: 'Botların mailleri okuması, yanıtlaması ve düzenlemesi için Gmail araçları',
          type: 'mcp',
          source: 'authored',
          tags: ['gmail'],
          connection: desiredConnection(),
          mcp_policy: desiredPolicy(),
          active: true,
        },
        { id: GMAIL_TOOLS_SKILL_ID },
      );
      this.gmail.markToolsRowCreated();
      return;
    }
    if (!this.gmail.toolsRowCreated()) this.gmail.markToolsRowCreated();
    const connection = desiredConnection();
    let current: unknown = null;
    try {
      current = this.secrets.resolveConnection(GMAIL_TOOLS_SKILL_ID, existing.connection);
    } catch {
      // A lost secret file just means the connection gets rewritten below.
    }
    const patch: { connection?: unknown; mcp_policy?: unknown; active?: boolean } = {};
    if (!isDeepStrictEqual(current, connection)) patch.connection = connection;
    if (!isDeepStrictEqual(existing.mcp_policy, desiredPolicy())) patch.mcp_policy = desiredPolicy();
    if (options.activate && !existing.active) patch.active = true;
    if (Object.keys(patch).length > 0) await this.skills.update(GMAIL_TOOLS_SKILL_ID, patch);
  }

  // The folder bots attach files from. A missing folder is created owner-only; a failure here never stops ensure.
  private prepareOutbox(): void {
    try {
      ensureOutboxDir();
    } catch {
      this.log.warn('gmail ek klasörü oluşturulamadı');
    }
  }

  async deactivate(): Promise<void> {
    const existing = this.skills.find(GMAIL_TOOLS_SKILL_ID);
    if (existing?.active) await this.skills.update(GMAIL_TOOLS_SKILL_ID, { active: false });
  }
}
