import { Module } from '@nestjs/common';
import { backendDataDir, defaultPluginsDir } from '../plugins/plugins.service';
import { SkillsModule } from '../skills/skills.module';
import { ClaudeSettingsController } from './claude-settings.controller';
import {
  CLAUDE_SETTINGS_OPTIONS,
  ClaudeSettingsService,
} from './claude-settings.service';

@Module({
  imports: [SkillsModule],
  controllers: [ClaudeSettingsController],
  providers: [
    ClaudeSettingsService,
    {
      provide: CLAUDE_SETTINGS_OPTIONS,
      useFactory: () => ({
        protectedDirs: [
          defaultPluginsDir(),
          ...(backendDataDir() ? [backendDataDir()!] : []),
        ],
      }),
    },
  ],
})
export class ClaudeSettingsModule {}
