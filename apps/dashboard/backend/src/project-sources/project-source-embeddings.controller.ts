import { BadRequestException, Body, Controller, Delete, Get, Put, Query } from '@nestjs/common';
import { ProjectSourceEmbeddingsService } from './project-source-embeddings.service';
import { parseOptionalInteger } from './project-sources.controller';

@Controller('project-source-embeddings')
export class ProjectSourceEmbeddingsController {
  constructor(private readonly embeddings: ProjectSourceEmbeddingsService) {}

  @Get('pending')
  pending(@Query('model_key') modelKey: string, @Query('limit') limit?: string) {
    return this.embeddings.pending(modelKey, parseOptionalInteger(limit, 'limit'));
  }

  @Get('stats')
  stats(@Query('model_key') modelKey: string) {
    return this.embeddings.stats(modelKey);
  }

  @Put()
  put(@Body() body: unknown) {
    if (!body || typeof body !== 'object' || Array.isArray(body)) throw new BadRequestException('İstek gövdesi geçersiz');
    const input = body as { model_key: string; items: unknown };
    this.embeddings.put(input.model_key, input.items);
    return { status: 'ok' };
  }

  @Delete()
  delete(@Query('except_model_key') exceptModelKey?: string) {
    this.embeddings.delete(exceptModelKey);
    return { status: 'deleted' };
  }
}
