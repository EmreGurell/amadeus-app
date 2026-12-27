import { Body, Controller, Get, Param, Post, Req } from '@nestjs/common';
import { fromThisComputer } from '../auth/this-computer';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { ClaudeSettingsService } from './claude-settings.service';

// Guarded like the other routes (global APP_GUARD). Only the desktop app on
// this computer may read Claude Code's files or import from them.
@Controller('claude-settings')
export class ClaudeSettingsController {
  constructor(private readonly service: ClaudeSettingsService) {}

  @Get()
  list(@Req() req: AuthenticatedRequest) {
    return this.service.list({ fromThisComputer: fromThisComputer(req) });
  }

  @Get('skills/:id')
  skill(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    return this.service.skillBody(id, {
      fromThisComputer: fromThisComputer(req),
    });
  }

  @Post('import')
  importSelected(@Body() body: unknown, @Req() req: AuthenticatedRequest) {
    return this.service.importSelected(body, {
      fromThisComputer: fromThisComputer(req),
    });
  }
}
