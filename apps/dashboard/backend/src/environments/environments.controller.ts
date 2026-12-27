import {
  Body,
  Controller,
  Delete,
  Get,
  HttpCode,
  HttpStatus,
  Param,
  Post,
  Put,
  Req,
} from '@nestjs/common';
import {
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import {
  EnvironmentsService,
  type HeartbeatInput,
  type RegisterEnvironmentInput,
} from './environments.service';

// Amadeus#27 6a-1. Auth is the global guard's: a paired device token (the
// gateway's own), a user session, or an explicit legacy service token. Ownership checks live in the service.
@Controller('environments')
export class EnvironmentsController {
  constructor(private readonly environments: EnvironmentsService) {}

  @Get()
  list() {
    return this.environments.list();
  }

  @Get(':id')
  get(@Param('id') id: string) {
    return this.environments.get(id);
  }

  @Put(':id')
  register(
    @Param('id') id: string,
    @Body() body: RegisterEnvironmentInput,
    @Req() req: AuthenticatedRequest,
  ) {
    return this.environments.register(id, body, requestIdentity(req));
  }

  @Post(':id/heartbeat')
  heartbeat(
    @Param('id') id: string,
    @Body() body: HeartbeatInput,
    @Req() req: AuthenticatedRequest,
  ) {
    return this.environments.heartbeat(id, body ?? {}, requestIdentity(req));
  }

  @Delete(':id')
  @HttpCode(HttpStatus.NO_CONTENT)
  remove(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    this.environments.remove(id, requestIdentity(req));
  }
}
