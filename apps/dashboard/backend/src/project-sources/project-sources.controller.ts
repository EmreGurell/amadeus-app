import {
  BadRequestException,
  Body,
  Controller,
  Delete,
  Get,
  Param,
  Post,
  Put,
  HttpCode,
  Query,
} from '@nestjs/common';
import { EventsService } from '../events/events.service';
import {
  assertSummaryVersionConditions,
  ProjectSourcesService,
} from './project-sources.service';

const PROJECT_ID_ERROR = 'Geçersiz sohbet projesi id';
const SOURCE_ID_ERROR = 'Geçersiz kaynak id';
const INVALID_FILE_CONTENT_ERROR = 'Geçersiz dosya içeriği';

type RequestBody = Record<string, unknown>;

export function parseChatProjectId(raw: string): number {
  return parsePositiveId(raw, PROJECT_ID_ERROR);
}

export function parseProjectSourceId(raw: string): number {
  return parsePositiveId(raw, SOURCE_ID_ERROR);
}

function parsePositiveId(raw: string, message: string): number {
  const id = Number(raw);
  if (!Number.isSafeInteger(id) || id < 1) {
    throw new BadRequestException(message);
  }
  return id;
}

export function parseOptionalInteger(
  raw: string | undefined,
  field: string,
): number | undefined {
  if (raw === undefined) return undefined;
  if (!/^-?\d+$/u.test(raw)) {
    throw new BadRequestException(`${field} geçerli bir tam sayı olmalı`);
  }
  const value = Number(raw);
  if (!Number.isSafeInteger(value)) {
    throw new BadRequestException(`${field} geçerli bir tam sayı olmalı`);
  }
  return value;
}

function requestObject(body: unknown): RequestBody {
  if (body === null || typeof body !== 'object' || Array.isArray(body)) {
    throw new BadRequestException('İstek gövdesi geçersiz');
  }
  return body as RequestBody;
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === 'string' && value.trim().length > 0;
}

// A character loop, not a regular expression: a regex over a multi-megabyte
// base64 string overflows the stack ("Maximum call stack size exceeded") and
// turned oversized uploads into a 500 instead of the service's 413.
function isValidBase64(value: string): boolean {
  if (value.length === 0 || value.length % 4 !== 0) return false;
  const padding = value.endsWith('==') ? 2 : value.endsWith('=') ? 1 : 0;
  const body = value.length - padding;
  for (let index = 0; index < body; index += 1) {
    const code = value.charCodeAt(index);
    const valid =
      (code >= 65 && code <= 90) ||
      (code >= 97 && code <= 122) ||
      (code >= 48 && code <= 57) ||
      code === 43 ||
      code === 47;
    if (!valid) return false;
  }
  return true;
}

@Controller()
export class ProjectSourcesController {
  constructor(
    private readonly sources: ProjectSourcesService,
    private readonly events: EventsService,
  ) {}

  @Get('project-source-summaries/pending')
  pendingSummaries(@Query('limit') limitRaw?: string) {
    return this.sources.listPendingSummaries(
      parseOptionalInteger(limitRaw, 'limit'),
    );
  }

  @Get('chat-projects/:id/sources')
  list(@Param('id') id: string) {
    return this.sources.list(parseChatProjectId(id));
  }

  // Keep the static route before :sourceId so "search" is not parsed as an id.
  @Get('chat-projects/:id/sources/search')
  search(
    @Param('id') id: string,
    @Query('q') query?: string,
    @Query('limit') limitRaw?: string,
  ) {
    if (typeof query !== 'string' || query.trim().length === 0) {
      throw new BadRequestException('q zorunludur');
    }
    return this.sources.search(
      parseChatProjectId(id),
      query,
      parseOptionalInteger(limitRaw, 'limit'),
    );
  }

  @Post('chat-projects/:id/sources/file')
  async addFile(@Param('id') id: string, @Body() rawBody: unknown) {
    const body = requestObject(rawBody);
    if (!isNonEmptyString(body.name)) {
      throw new BadRequestException('name boş olamaz');
    }
    if (
      typeof body.content_base64 !== 'string' ||
      !isValidBase64(body.content_base64)
    ) {
      throw new BadRequestException(INVALID_FILE_CONTENT_ERROR);
    }
    const projectId = parseChatProjectId(id);
    const source = await this.sources.addFile(projectId, {
      name: body.name,
      content_base64: body.content_base64,
    });
    this.events.record('project_sources', String(source.id), 'created');
    return source;
  }

  @Post('chat-projects/:id/sources/search')
  @HttpCode(200)
  searchHybrid(@Param('id') id: string, @Body() rawBody: unknown) {
    const body = requestObject(rawBody);
    if (!isNonEmptyString(body.q)) throw new BadRequestException('q zorunludur');
    if (body.limit !== undefined && (typeof body.limit !== 'number' || !Number.isSafeInteger(body.limit))) {
      throw new BadRequestException('limit geçerli bir tam sayı olmalı');
    }
    if (body.model_key !== undefined && typeof body.model_key !== 'string') throw new BadRequestException('model_key metin olmalı');
    if (body.vector !== undefined && (!Array.isArray(body.vector) || body.vector.some((item) => typeof item !== 'number' || !Number.isFinite(item)))) {
      throw new BadRequestException('vector sonlu sayılar içeren dizi olmalı');
    }
    return this.sources.search(parseChatProjectId(id), body.q, body.limit as number | undefined, {
      vector: body.vector as number[] | undefined,
      model_key: body.model_key as string | undefined,
    });
  }

  @Post('chat-projects/:id/sources/text')
  addText(@Param('id') id: string, @Body() rawBody: unknown) {
    const body = requestObject(rawBody);
    if (!isNonEmptyString(body.title)) {
      throw new BadRequestException('title boş olamaz');
    }
    if (typeof body.text !== 'string') {
      throw new BadRequestException('text metin olmalı');
    }
    const source = this.sources.addText(parseChatProjectId(id), {
      title: body.title,
      text: body.text,
    });
    this.events.record('project_sources', String(source.id), 'created');
    return source;
  }

  @Post('chat-projects/:id/sources/url')
  async addUrl(@Param('id') id: string, @Body() rawBody: unknown) {
    const body = requestObject(rawBody);
    const source = await this.sources.addUrl(parseChatProjectId(id), {
      url: body.url,
    });
    this.events.record('project_sources', String(source.id), 'created');
    return source;
  }

  @Post('chat-projects/:id/sources/vault')
  async addVault(@Param('id') id: string, @Body() rawBody: unknown) {
    const body = requestObject(rawBody);
    const source = await this.sources.addVault(parseChatProjectId(id), {
      ref: body.ref,
    });
    this.events.record('project_sources', String(source.id), 'created');
    return source;
  }

  @Get('chat-projects/:id/sources/:sourceId')
  get(@Param('id') id: string, @Param('sourceId') sourceId: string) {
    return this.sources.get(
      parseChatProjectId(id),
      parseProjectSourceId(sourceId),
    );
  }

  @Post('chat-projects/:id/sources/:sourceId/refresh')
  async refreshUrl(
    @Param('id') id: string,
    @Param('sourceId') sourceId: string,
  ) {
    const projectId = parseChatProjectId(id);
    const parsedSourceId = parseProjectSourceId(sourceId);
    const source = await this.sources.refreshUrl(projectId, parsedSourceId);
    this.events.record('project_sources', String(parsedSourceId), 'updated');
    return source;
  }

  @Get('chat-projects/:id/sources/:sourceId/read')
  read(
    @Param('id') id: string,
    @Param('sourceId') sourceId: string,
    @Query('offset') offsetRaw?: string,
    @Query('limit') limitRaw?: string,
  ) {
    return this.sources.read(
      parseChatProjectId(id),
      parseProjectSourceId(sourceId),
      {
        offset: parseOptionalInteger(offsetRaw, 'offset'),
        limit: parseOptionalInteger(limitRaw, 'limit'),
      },
    );
  }

  @Delete('chat-projects/:id/sources/:sourceId')
  async remove(@Param('id') id: string, @Param('sourceId') sourceId: string) {
    const projectId = parseChatProjectId(id);
    const parsedSourceId = parseProjectSourceId(sourceId);
    await this.sources.remove(projectId, parsedSourceId);
    this.events.record('project_sources', String(parsedSourceId), 'deleted');
    return { status: 'deleted' };
  }

  @Put('chat-projects/:id/sources/:sourceId/summary')
  setSummary(
    @Param('id') id: string,
    @Param('sourceId') sourceId: string,
    @Body() rawBody: unknown,
  ) {
    const body = requestObject(rawBody);
    const hasSummary = Object.prototype.hasOwnProperty.call(body, 'summary');
    const hasFailed = Object.prototype.hasOwnProperty.call(body, 'failed');
    if (
      (!hasSummary && !hasFailed) ||
      (hasSummary && typeof body.summary !== 'string') ||
      (hasFailed && typeof body.failed !== 'boolean')
    ) {
      throw new BadRequestException('summary veya failed gerekli');
    }
    const projectId = parseChatProjectId(id);
    const parsedSourceId = parseProjectSourceId(sourceId);
    assertSummaryVersionConditions({
      if_updated_at: body.if_updated_at,
      if_content_version: body.if_content_version,
    });
    this.sources.setSummary(projectId, parsedSourceId, {
      ...(hasSummary ? { summary: body.summary as string } : {}),
      ...(hasFailed ? { failed: body.failed as boolean } : {}),
      ...(body.if_updated_at === undefined
        ? {}
        : { if_updated_at: body.if_updated_at as string }),
      ...(body.if_content_version === undefined
        ? {}
        : { if_content_version: body.if_content_version as number }),
    });
    this.events.record('project_sources', String(parsedSourceId), 'updated');
    return { status: 'ok' };
  }
}
