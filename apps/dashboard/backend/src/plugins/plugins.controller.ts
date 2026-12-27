import { Body, Controller, Delete, Get, Param, Patch, Post, Req } from '@nestjs/common';
import { fromThisComputer } from '../auth/this-computer';
import type { AuthenticatedRequest } from '../devices/auth-identity';
import { PluginsService } from './plugins.service';

// Guarded like the skills routes (global APP_GUARD). Only a person's client
// calls these: there is no agent tool that installs.
@Controller('plugins')
export class PluginsController {
  constructor(private readonly pluginsService: PluginsService) {}

  @Get()
  list() {
    return this.pluginsService.list();
  }

  // H8.2-5a: plugin lists. Declared before the ":id" routes; a list id never
  // reaches a plugin route (see the route test).
  @Get('marketplaces')
  marketplaces() {
    return this.pluginsService.listMarketplaces();
  }

  @Post('marketplaces')
  addMarketplace(@Body() body: { source?: unknown }, @Req() req: AuthenticatedRequest) {
    return this.pluginsService.addMarketplace(body?.source, { fromThisComputer: fromThisComputer(req) });
  }

  @Post('marketplaces/:id/refresh')
  refreshMarketplace(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    return this.pluginsService.refreshMarketplace(id, { fromThisComputer: fromThisComputer(req) });
  }

  @Delete('marketplaces/:id')
  removeMarketplace(@Param('id') id: string) {
    return this.pluginsService.removeMarketplace(id);
  }

  // `{source}` or `{marketplace_id, plugin}`; nothing else.
  @Post('inspect')
  inspect(@Body() body: unknown, @Req() req: AuthenticatedRequest) {
    return this.pluginsService.inspectRequest(body, { fromThisComputer: fromThisComputer(req) });
  }

  @Post('install')
  install(@Body() body: unknown) {
    return this.pluginsService.installRequest(body);
  }

  // Names and ids of what a plugin installed; read-only (the gateway tells the
  // model what a plugin install brought, H8.2-4).
  @Get(':id/summary')
  summary(@Param('id') id: string) {
    return this.pluginsService.summary(id);
  }

  @Get(':id/connections')
  connections(@Param('id') id: string) {
    return this.pluginsService.connections(id);
  }

  @Post(':id/connections')
  addConnection(@Param('id') id: string, @Body() body: { server?: unknown; values?: unknown }, @Req() req: AuthenticatedRequest) {
    return this.pluginsService.addConnection(id, body, { fromThisComputer: fromThisComputer(req) });
  }

  @Post(':id/connections/:server/reapprove')
  reapprove(
    @Param('id') id: string,
    @Param('server') server: string,
    @Body() body: { values?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    return this.pluginsService.reapprove(id, server, body, { fromThisComputer: fromThisComputer(req) });
  }

  @Delete(':id/connections/:server')
  removeConnection(@Param('id') id: string, @Param('server') server: string) {
    return this.pluginsService.removeConnection(id, server);
  }

  // Looks at the same source again; installs nothing.
  @Post(':id/check-update')
  checkUpdate(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    return this.pluginsService.checkUpdate(id, { fromThisComputer: fromThisComputer(req) });
  }

  @Post(':id/update')
  update(@Param('id') id: string, @Body() body: { update_id?: unknown }) {
    return this.pluginsService.update(id, body?.update_id);
  }

  @Patch(':id')
  setActive(@Param('id') id: string, @Body() body: { active?: unknown }) {
    return this.pluginsService.setActive(id, body?.active);
  }

  @Delete(':id')
  remove(@Param('id') id: string) {
    return this.pluginsService.remove(id);
  }
}
