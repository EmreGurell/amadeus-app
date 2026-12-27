import { Module } from '@nestjs/common';
import { GithubAuthModule } from '../github-auth/github-auth.module';
import { RulesModule } from '../rules/rules.module';
import { TasksController } from './tasks.controller';
import { TasksService } from './tasks.service';

@Module({
  // Amadeus#27 6e-3: GithubAuthModule exports TokenStoreService - the same
  // stored OAuth token ProjectsService.cloneCredential (6d-2) already
  // reuses, now reused a second time to push and open a PR.
  imports: [RulesModule, GithubAuthModule],
  controllers: [TasksController],
  providers: [TasksService],
})
export class TasksModule {}
