import { Module } from '@nestjs/common';
import { APP_GUARD } from '@nestjs/core';
import { AccountsModule } from './accounts/accounts.module';
import { AgentsModule } from './agents/agents.module';
import { AuthModule } from './auth/auth.module';
import { AppController } from './app.controller';
import { AppService } from './app.service';
import { ChatModule } from './chat/chat.module';
import { DatabaseModule } from './db/database.module';
import { DevicesModule } from './devices/devices.module';
import { EnvironmentsModule } from './environments/environments.module';
import { EventsModule } from './events/events.module';
import { GithubAuthModule } from './github-auth/github-auth.module';
import { HarnessModule } from './harness/harness.module';
import { MemoryModule } from './memory/memory.module';
import { ClaudeSettingsModule } from './claude-settings/claude-settings.module';
import { PhoneLinkModule } from './phone-link/phone-link.module';
import { PluginsModule } from './plugins/plugins.module';
import { ProjectsModule } from './projects/projects.module';
import { PushModule } from './push/push.module';
import { ProjectSourcesModule } from './project-sources/project-sources.module';
import { ReceiptsModule } from './receipts/receipts.module';
import { RulesModule } from './rules/rules.module';
import { SkillsModule } from './skills/skills.module';
import { SyncModule } from './sync/sync.module';
import { TasksModule } from './tasks/tasks.module';
import { TasksAuthGuard } from './tasks/tasks-auth.guard';
import { VoiceSettingsModule } from './voice/voice-settings.module';

@Module({
  imports: [
    DatabaseModule,
    EventsModule,
    DevicesModule,
    AuthModule,
    EnvironmentsModule,
    AccountsModule,
    AgentsModule,
    ChatModule,
    GithubAuthModule,
    HarnessModule,
    MemoryModule,
    PhoneLinkModule,
    PluginsModule,
    ClaudeSettingsModule,
    ProjectsModule,
    ProjectSourcesModule,
    PushModule,
    ReceiptsModule,
    RulesModule,
    SkillsModule,
    SyncModule,
    TasksModule,
    VoiceSettingsModule,
  ],
  controllers: [AppController],
  providers: [
    AppService,
    // All backend routes require authentication, on desktop and VPS alike,
    // except those explicitly marked PublicRoute.
    { provide: APP_GUARD, useClass: TasksAuthGuard },
  ],
})
export class AppModule {}
