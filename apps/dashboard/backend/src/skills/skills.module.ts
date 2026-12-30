import { Module } from '@nestjs/common';
import { AgentsModule } from '../agents/agents.module';
import { McpOAuthService } from './mcp-oauth.service';
import { SkillImportService } from './skill-import.service';
import { SkillSecretsService } from './skill-secrets.service';
import { AgentSkillsController, SkillsController } from './skills.controller';
import { SkillsService } from './skills.service';

@Module({
  imports: [AgentsModule],
  controllers: [SkillsController, AgentSkillsController],
  providers: [SkillsService, SkillImportService, SkillSecretsService, McpOAuthService],
  exports: [SkillsService, SkillSecretsService],
})
export class SkillsModule {}
