import {
  BadRequestException,
  Body,
  ConflictException,
  Controller,
  Delete,
  Get,
  HttpCode,
  HttpStatus,
  Post,
  Req,
} from '@nestjs/common';
import {
  PublicRoute,
  type AuthenticatedRequest,
} from '../devices/auth-identity';
import { AuthService } from './auth.service';
import { directLoopback, userId } from './auth.controller';
import { githubConfigured } from '../github-auth/github-auth.service';
import { GithubSignInService } from './github-sign-in.service';
import { GoogleSignInService } from './google-sign-in.service';
import { LocalOwnerService } from './local-owner.service';

interface GoogleBody {
  id_token?: unknown;
  client_id?: unknown;
  username?: unknown;
  label?: unknown;
}

interface FlowBody {
  intent?: unknown;
  flow_id?: unknown;
  username?: unknown;
  label?: unknown;
}

function label(body: { label?: unknown }): string | undefined {
  if (body?.label === undefined) return undefined;
  if (typeof body.label !== 'string') {
    throw new BadRequestException('label must be a string');
  }
  return body.label;
}

// M10-112: sign-in providers. start/poll/setup are public (there is no
// session yet); link/unlink ride the global guard and need a user session.
@Controller('auth/providers/github')
export class ProviderAuthController {
  constructor(
    private readonly github: GithubSignInService,
    private readonly auth: AuthService,
  ) {}

  @PublicRoute()
  @Post('start')
  start(@Body() body: FlowBody, @Req() req: AuthenticatedRequest) {
    if (body?.intent === 'setup') {
      // Same rule as password setup: the first account is created locally.
      directLoopback(req);
      return this.github.start('setup');
    }
    if (body?.intent !== undefined && body.intent !== 'login') {
      throw new BadRequestException('intent must be login or setup');
    }
    return this.github.start('login');
  }

  @PublicRoute()
  @Post('poll')
  @HttpCode(HttpStatus.OK)
  poll(@Body() body: FlowBody) {
    return this.github.poll(body?.flow_id, label(body));
  }

  // Knowing the random flow id is enough to abandon it; nothing else leaks.
  @PublicRoute()
  @Post('cancel')
  @HttpCode(HttpStatus.NO_CONTENT)
  cancel(@Body() body: FlowBody) {
    this.github.cancel(body?.flow_id);
  }

  @PublicRoute()
  @Post('setup')
  setup(@Body() body: FlowBody, @Req() req: AuthenticatedRequest) {
    directLoopback(req);
    return this.github.completeSetup(
      body?.flow_id,
      body?.username,
      label(body),
    );
  }

  @Post('link/start')
  linkStart(@Req() req: AuthenticatedRequest) {
    return this.github.start('link', userId(req));
  }

  @Post('link/poll')
  @HttpCode(HttpStatus.OK)
  linkPoll(@Body() body: FlowBody, @Req() req: AuthenticatedRequest) {
    return this.github.poll(body?.flow_id, undefined, userId(req));
  }

  @Delete('link')
  unlink(@Req() req: AuthenticatedRequest) {
    const id = userId(req);
    this.github.unlink(id);
    return this.auth.account(id);
  }
}

// What a sign-in screen may offer: only the providers this server can finish.
@Controller('auth/providers')
export class SignInOptionsController {
  constructor(private readonly google: GoogleSignInService) {}

  @PublicRoute()
  @Get()
  options() {
    return {
      google: this.google.clientId() !== undefined,
      github: githubConfigured(),
    };
  }
}

// Google: the desktop app does the browser part and posts the ID token,
// which the backend verifies against the client id configured here.
@Controller('auth/providers/google')
export class GoogleAuthController {
  constructor(
    private readonly google: GoogleSignInService,
    private readonly auth: AuthService,
  ) {}

  @PublicRoute()
  @Get('status')
  status() {
    return { configured: this.google.clientId() !== undefined };
  }

  @Post('config')
  @HttpCode(HttpStatus.OK)
  config(@Body() body: GoogleBody, @Req() req: AuthenticatedRequest) {
    userId(req);
    return this.google.configure(body?.client_id);
  }

  // Before the first account exists there is no session to configure with;
  // allow it like password setup: only directly on this machine.
  @PublicRoute()
  @Post('setup-config')
  @HttpCode(HttpStatus.OK)
  setupConfig(@Body() body: GoogleBody, @Req() req: AuthenticatedRequest) {
    directLoopback(req);
    if (!this.auth.setupRequired()) {
      throw new ConflictException('Kurulum zaten yapılmış; giriş yapın');
    }
    return this.google.configure(body?.client_id);
  }

  @PublicRoute()
  @Post('login')
  @HttpCode(HttpStatus.OK)
  login(@Body() body: GoogleBody) {
    return this.google.login(body?.id_token, label(body));
  }

  @PublicRoute()
  @Post('setup')
  setup(@Body() body: GoogleBody, @Req() req: AuthenticatedRequest) {
    directLoopback(req);
    return this.google.setup(body?.id_token, body?.username, label(body));
  }

  @Post('link')
  @HttpCode(HttpStatus.OK)
  link(@Body() body: GoogleBody, @Req() req: AuthenticatedRequest) {
    return this.google.link(userId(req), body?.id_token);
  }

  @Delete('link')
  unlink(@Req() req: AuthenticatedRequest) {
    const id = userId(req);
    this.google.unlink(id);
    return this.auth.account(id);
  }
}

// The desktop app on this Mac signs in to its own backend with the owner key
// (no login screen). Direct loopback only, like first-run setup.
@Controller('auth/local')
export class LocalOwnerController {
  constructor(private readonly owner: LocalOwnerService) {}

  @PublicRoute()
  @Post('session')
  @HttpCode(HttpStatus.OK)
  session(
    @Body() body: { key?: unknown; label?: unknown },
    @Req() req: AuthenticatedRequest,
  ) {
    directLoopback(req);
    return this.owner.session(body?.key, label(body));
  }
}
