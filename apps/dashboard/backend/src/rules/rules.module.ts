import { Module } from '@nestjs/common';
import { EventsController, RulesController } from './rules.controller';
import { RulesService } from './rules.service';
import { RuleDraftService } from './rule-draft.service';
import { DiscordBotModule } from '../discord/discord-bot';
import { GmailAuthModule } from '../gmail/gmail-auth.module';
import { SkillsModule } from '../skills/skills.module';

@Module({
  imports: [SkillsModule, GmailAuthModule, DiscordBotModule],
  controllers: [RulesController, EventsController],
  providers: [RulesService, RuleDraftService],
  exports: [RulesService],
})
export class RulesModule {}
