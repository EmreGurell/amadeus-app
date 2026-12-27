import {
  Body,
  Controller,
  Delete,
  ForbiddenException,
  Get,
  Param,
  Post,
  Put,
  Query,
  Req,
  Res,
} from '@nestjs/common';
import type { Response } from 'express';
import {
  requestIdentity,
  type AuthenticatedRequest,
  type RequestIdentity,
} from '../devices/auth-identity';
import type { PutAvatarInput } from './agent-avatar';
import {
  AgentsService,
  type CreateAgentInput,
  type UpdateAgentInput,
} from './agents.service';

const AVATAR_CACHE_IMMUTABLE = 'private, max-age=31536000, immutable';
const AVATAR_CACHE_REVALIDATE = 'private, no-cache';

// M12: avatar writes are the owner's decision. User sessions, the legacy
// service token and the unauthenticated-local fallback count as the owner;
// every other identity (paired devices, the reviewer credential) may read
// avatars but not change them. This is an allow-list on purpose: a new
// RequestIdentity kind added later must be denied until someone decides it
// may write, instead of silently inheriting write access.
const AVATAR_WRITER_KINDS: ReadonlySet<RequestIdentity['kind']> = new Set([
  'user',
  'legacy',
  'local',
]);

function assertAvatarWriter(req: AuthenticatedRequest): void {
  const identity = requestIdentity(req);
  if (!AVATAR_WRITER_KINDS.has(identity.kind)) {
    throw new ForbiddenException(
      'Avatarı yalnız Amadeus sahibi değiştirebilir',
    );
  }
}

// ifNoneMatchHits implements the RFC 9110 weak comparison If-None-Match
// uses: any listed tag (W/ prefix ignored) or "*" matches.
function ifNoneMatchHits(
  header: string | string[] | undefined,
  etag: string,
): boolean {
  if (header === undefined) return false;
  const value = Array.isArray(header) ? header.join(',') : header;
  return value
    .split(',')
    .map((tag) => tag.trim().replace(/^W\//, ''))
    .some((tag) => tag === '*' || tag === etag);
}

@Controller('agents')
export class AgentsController {
  constructor(private readonly agentsService: AgentsService) {}

  @Get()
  list() {
    return this.agentsService.list();
  }

  @Get(':id/avatar')
  getAvatar(
    @Param('id') id: string,
    @Query('rev') rev: string | undefined,
    @Req() req: AuthenticatedRequest,
    @Res() res: Response,
  ) {
    const avatar = this.agentsService.getAvatar(id);
    const etag = `"${avatar.rev}"`;
    res.setHeader('ETag', etag);
    res.setHeader('X-Content-Type-Options', 'nosniff');
    res.setHeader('Content-Security-Policy', "default-src 'none'");
    res.setHeader(
      'Cache-Control',
      rev === avatar.rev ? AVATAR_CACHE_IMMUTABLE : AVATAR_CACHE_REVALIDATE,
    );
    if (ifNoneMatchHits(req.headers['if-none-match'], etag)) {
      res.status(304).end();
      return;
    }
    res.status(200).setHeader('Content-Type', 'image/png');
    res.end(avatar.image);
  }

  @Put(':id/avatar')
  putAvatar(
    @Param('id') id: string,
    @Body() body: PutAvatarInput,
    @Req() req: AuthenticatedRequest,
  ) {
    assertAvatarWriter(req);
    return this.agentsService.putAvatar(id, body);
  }

  @Delete(':id/avatar')
  deleteAvatar(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    assertAvatarWriter(req);
    this.agentsService.deleteAvatar(id);
    return { status: 'deleted' };
  }

  @Get(':id')
  get(@Param('id') id: string) {
    return this.agentsService.get(id);
  }

  @Post()
  create(@Body() body: CreateAgentInput) {
    return this.agentsService.create(body);
  }

  @Put(':id')
  update(@Param('id') id: string, @Body() body: UpdateAgentInput) {
    return this.agentsService.update(id, body);
  }

  @Delete(':id')
  async remove(@Param('id') id: string) {
    await this.agentsService.remove(id);
    return { status: 'deleted' };
  }
}
