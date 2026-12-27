import {
  Body,
  Controller,
  ForbiddenException,
  Get,
  HttpCode,
  HttpStatus,
  Post,
  Req,
  UnauthorizedException,
} from '@nestjs/common';
import {
  PublicRoute,
  requestIdentity,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import { AuthService, type CredentialsInput } from './auth.service';
import { hasProxyHeaders, isLoopbackPeer } from './loopback-peer';

export function userId(req: AuthenticatedRequest): string {
  const identity = requestIdentity(req);
  if (identity.kind !== 'user') {
    throw new ForbiddenException('Bu işlem bir kullanıcı oturumu gerektirir');
  }
  return identity.id;
}

export function directLoopback(req: AuthenticatedRequest): void {
  // A same-machine proxy also has a loopback peer; require a direct request.
  if (
    !isLoopbackPeer(req.socket.remoteAddress) ||
    hasProxyHeaders(req.headers)
  ) {
    throw new ForbiddenException(
      'İlk hesabı sunucunun bulunduğu makinede doğrudan, proxy olmadan loopback üzerinden veya npm run auth:create-account -- <username> ile oluşturun; uzaktan ilk kurulum kapalıdır.',
    );
  }
}

// Amadeus#27 6a-3. status/setup/login are public by necessity (there is no
// credential yet); everything else rides the global guard.
@Controller('auth')
export class AuthController {
  constructor(private readonly auth: AuthService) {}

  @PublicRoute()
  @Get('status')
  status() {
    return { setup_required: this.auth.setupRequired() };
  }

  @PublicRoute()
  @Post('setup')
  setup(@Body() body: CredentialsInput, @Req() req: AuthenticatedRequest) {
    directLoopback(req);
    return this.auth.setup(body);
  }

  @PublicRoute()
  @Post('login')
  @HttpCode(HttpStatus.OK)
  login(@Body() body: CredentialsInput) {
    return this.auth.login(body);
  }

  // Public: the session token it replaces has usually expired already.
  @PublicRoute()
  @Post('refresh')
  @HttpCode(HttpStatus.OK)
  refresh(@Body() body: { refresh_token?: unknown }) {
    if (typeof body?.refresh_token !== 'string') {
      throw new UnauthorizedException('invalid refresh token');
    }
    return this.auth.refresh(body.refresh_token);
  }

  @Get('me')
  me(@Req() req: AuthenticatedRequest) {
    const identity = requestIdentity(req);
    if (identity.kind !== 'user') return identity;
    // The expired-session screen offers only the providers linked here.
    const account = this.auth.account(identity.id);
    return {
      ...identity,
      linked_providers: account.providers.map((p) => p.provider),
    };
  }

  @Get('account')
  account(@Req() req: AuthenticatedRequest) {
    return this.auth.account(userId(req));
  }

  @Post('username')
  @HttpCode(HttpStatus.OK)
  rename(
    @Body() body: { username?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    return this.auth.rename(userId(req), body?.username);
  }

  @Post('password')
  @HttpCode(HttpStatus.NO_CONTENT)
  setPassword(
    @Body() body: { password?: unknown; current_password?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    this.auth.setPassword(userId(req), body);
  }

  @Post('logout')
  @HttpCode(HttpStatus.NO_CONTENT)
  logout(@Req() req: AuthenticatedRequest) {
    const header = req.headers['authorization'];
    if (typeof header !== 'string' || !header.startsWith('Bearer ')) {
      throw new UnauthorizedException('missing bearer token');
    }
    this.auth.logout(header.slice('Bearer '.length));
  }
}
