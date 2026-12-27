import { Module } from '@nestjs/common';
import { SkillsModule } from '../skills/skills.module';
import { PluginsController } from './plugins.controller';
import { backendDataDir, defaultPluginsDir, PLUGIN_OPTIONS, PluginsService } from './plugins.service';

@Module({
  imports: [SkillsModule],
  controllers: [PluginsController],
  providers: [
    PluginsService,
    { provide: PLUGIN_OPTIONS, useFactory: () => ({ dir: defaultPluginsDir(), dataDir: backendDataDir() }) },
  ],
})
export class PluginsModule {}
