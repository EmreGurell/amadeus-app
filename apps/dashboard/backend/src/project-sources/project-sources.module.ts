import { Module } from '@nestjs/common';
import { ProjectSourcesController } from './project-sources.controller';
import { ProjectSourcesService } from './project-sources.service';
import { HttpUrlFetcher, URL_FETCHER } from './url-fetch';
import { HttpVaultGatewayClient, VAULT_GATEWAY_CLIENT } from './vault-gateway';
import { ProjectSourceEmbeddingsController } from './project-source-embeddings.controller';
import { ProjectSourceEmbeddingsService } from './project-source-embeddings.service';

@Module({
  controllers: [ProjectSourcesController, ProjectSourceEmbeddingsController],
  providers: [
    ProjectSourcesService,
    ProjectSourceEmbeddingsService,
    { provide: URL_FETCHER, useClass: HttpUrlFetcher },
    { provide: VAULT_GATEWAY_CLIENT, useClass: HttpVaultGatewayClient },
  ],
})
export class ProjectSourcesModule {}
