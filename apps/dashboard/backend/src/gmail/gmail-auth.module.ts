import { Module } from '@nestjs/common';
import { SkillsModule } from '../skills/skills.module';
import { GmailAuthController } from './gmail-auth.controller';
import { GmailAuthService } from './gmail-auth.service';
import { GmailToolsConnectorService } from './gmail-tools-connector.service';

@Module({
  imports: [SkillsModule],
  controllers: [GmailAuthController],
  providers: [GmailAuthService, GmailToolsConnectorService],
  exports: [GmailAuthService],
})
export class GmailAuthModule {}
