import { Body, Controller, Delete, Get, Param, Post, Put, Query, Req } from '@nestjs/common';
import { userId } from '../auth/auth.controller';
import { requestIdentity, type AuthenticatedRequest } from '../devices/auth-identity';
import { DevicesService } from '../devices/devices.service';
import {
  AccountsService,
  phoneAccountView,
  type AccountView,
  type CreateAccountInput,
  type PhoneAccountView,
  type UpdateAccountInput,
} from './accounts.service';

// The platforms the mobile app enrolls as (apps/mobile MobileDevice). Every
// other device keeps the whole account: the gateway pulls its roster with a
// device credential, 'other' when the desktop app provisions it (src-tauri
// auth.rs) and, in centre mode, whatever device token the desktop was
// connected with (deploy/local/amadeus-gateway-launcher.zsh); it needs
// secret_ref, config_path and base_url (internal/accounts bootstrap.go).
const PHONE_PLATFORMS: readonly string[] = ['ios', 'android'];

// Reading is open to every identity the guard lets in (the gateway pulls its
// roster, the phone its model picker and account list). A phone reads a
// narrower account (phoneAccountView, H3.1d-3). Writing takes the owner's
// session: a write can hand the gateway an API key, or say where one is sent
// (H3.1c).
@Controller('accounts')
export class AccountsController {
  constructor(
    private readonly accountsService: AccountsService,
    private readonly devices: DevicesService,
  ) {}

  private isPhone(req: AuthenticatedRequest): boolean {
    const identity = requestIdentity(req);
    if (identity.kind !== 'device') return false;
    const platform = this.devices.platformOf(identity.id);
    return platform !== undefined && PHONE_PLATFORMS.includes(platform);
  }

  // Literal /login* routes are declared before the /:id wildcard below -
  // NestJS/Express match routes in declaration order, so "login" would
  // otherwise be swallowed by @Get(':id') as if it were an account id.
  @Post('login')
  startLogin(@Body() body: { account_id: string; brand: string; install?: boolean }, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.accountsService.startLogin(body.account_id, body.brand, body.install === true);
  }

  @Get('login/:sessionId')
  pollLogin(@Param('sessionId') sessionId: string) {
    return this.accountsService.pollLogin(sessionId);
  }

  @Post('login/:sessionId/code')
  sendLoginCode(
    @Param('sessionId') sessionId: string,
    @Body() body: { code?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    userId(req);
    return this.accountsService.sendLoginCode(sessionId, body?.code);
  }

  @Post('login/:sessionId/cancel')
  cancelLogin(@Param('sessionId') sessionId: string, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.accountsService.cancelLogin(sessionId);
  }

  @Post('login/:sessionId/finalize')
  finalizeLogin(@Param('sessionId') sessionId: string, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.accountsService.finalizeLogin(sessionId);
  }

  // Literal /usage before /:id - same reason as /login* above. Amadeus#27 1c.
  @Get('usage')
  usage(@Query('refresh') refresh?: string) {
    return this.accountsService.usage(refresh === 'true');
  }

  @Get('providers')
  providers() {
    return this.accountsService.providers();
  }

  @Get()
  async list(@Req() req: AuthenticatedRequest): Promise<AccountView[] | PhoneAccountView[]> {
    const views = await this.accountsService.list();
    return this.isPhone(req) ? views.map(phoneAccountView) : views;
  }

  @Get(':id')
  async get(@Param('id') id: string, @Req() req: AuthenticatedRequest): Promise<AccountView | PhoneAccountView> {
    const view = await this.accountsService.get(id);
    return this.isPhone(req) ? phoneAccountView(view) : view;
  }

  @Post()
  create(@Body() body: CreateAccountInput, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.accountsService.create(body);
  }

  @Put(':id')
  update(@Param('id') id: string, @Body() body: UpdateAccountInput, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.accountsService.update(id, body);
  }

  @Delete(':id')
  async remove(@Param('id') id: string, @Req() req: AuthenticatedRequest) {
    userId(req);
    await this.accountsService.remove(id);
    return { status: 'deleted' };
  }
}
