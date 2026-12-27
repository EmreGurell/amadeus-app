import { Module } from '@nestjs/common';
import { EnvironmentsModule } from '../environments/environments.module';
import { GithubAuthModule } from '../github-auth/github-auth.module';
import { ProjectsController } from './projects.controller';
import { ProjectsService } from './projects.service';

@Module({
  imports: [EnvironmentsModule, GithubAuthModule],
  controllers: [ProjectsController],
  providers: [ProjectsService],
})
export class ProjectsModule {}
