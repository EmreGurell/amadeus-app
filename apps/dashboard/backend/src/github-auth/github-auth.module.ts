import { Module } from '@nestjs/common';
import { GithubAuthController } from './github-auth.controller';
import { GithubAuthService } from './github-auth.service';
import { ReposService } from './repos.service';
import { TokenStoreService } from './token-store.service';
import { VaultConfigService } from './vault-config.service';

@Module({
  controllers: [GithubAuthController],
  providers: [GithubAuthService, ReposService, TokenStoreService, VaultConfigService],
  // Amadeus#27 6d-2: ProjectsModule reuses the same stored OAuth token to
  // clone a project's GitHub source - one credential, not a second one.
  exports: [TokenStoreService],
})
export class GithubAuthModule {}
