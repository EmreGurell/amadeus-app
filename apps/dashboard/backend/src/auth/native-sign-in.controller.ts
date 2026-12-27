import {
  Body,
  Controller,
  ForbiddenException,
  Get,
  HttpCode,
  HttpStatus,
  Post,
  Query,
  Req,
  Res,
} from '@nestjs/common';
import type { Request, Response } from 'express';
import { randomBytes } from 'node:crypto';
import { PublicRoute } from '../devices/auth-identity';
import { nativeCookieHeader, readNativeCookie } from './native-cookie';
import { expiredPage, loginPage, pageHeaders } from './native-login-page';
import { NativeSignInService } from './native-sign-in.service';
import { OAuthSignInService } from './oauth-sign-in.service';

function setCookie(req: Request, res: Response, value: string, maxAge: number) {
  res.setHeader('Set-Cookie', nativeCookieHeader(req, value, maxAge));
}

// The page posts with fetch from its own origin; anything else carrying the
// cookie (a cross-site form, another site's script) is refused.
function sameOrigin(req: Request) {
  const origin = req.headers.origin;
  if (origin === undefined) return;
  let host: string | undefined;
  try {
    host = new URL(origin).host;
  } catch {
    host = undefined;
  }
  if (host !== req.headers.host) throw new ForbiddenException();
}

// H2: system-browser sign-in for the desktop app (RFC 8252). All public: the
// person has no session here yet; the PKCE verifier and the HttpOnly cookie
// tie the steps together.
@Controller('auth/native')
export class NativeSignInController {
  constructor(
    private readonly native: NativeSignInService,
    private readonly oauth: OAuthSignInService,
  ) {}

  @PublicRoute()
  @Get('authorize')
  authorize(
    @Query() query: Record<string, unknown>,
    @Req() req: Request,
    @Res() res: Response,
  ) {
    const handle = this.native.authorize(query);
    setCookie(req, res, handle, 600);
    res.setHeader('Cache-Control', 'no-store');
    res.redirect(302, 'login');
  }

  @PublicRoute()
  @Get('login')
  login(@Req() req: Request, @Res() res: Response) {
    const nonce = randomBytes(16).toString('base64');
    const live = this.native.isPending(readNativeCookie(req));
    res.set(pageHeaders(nonce));
    res
      .status(live ? 200 : 410)
      .send(
        live ? loginPage(nonce, this.oauth.providers()) : expiredPage(nonce),
      );
  }

  @PublicRoute()
  @Post('password')
  @HttpCode(HttpStatus.OK)
  password(
    @Body() body: { username?: unknown; password?: unknown },
    @Req() req: Request,
    @Res({ passthrough: true }) res: Response,
  ) {
    sameOrigin(req);
    res.setHeader('Cache-Control', 'no-store');
    const redirect = this.native.password(readNativeCookie(req), body);
    setCookie(req, res, '', 0);
    return { redirect };
  }

  @PublicRoute()
  @Post('token')
  @HttpCode(HttpStatus.OK)
  token(
    @Body() body: { code?: unknown; code_verifier?: unknown; label?: unknown },
    @Res({ passthrough: true }) res: Response,
  ) {
    res.setHeader('Cache-Control', 'no-store');
    const label = typeof body?.label === 'string' ? body.label : undefined;
    return this.native.redeem(body?.code, body?.code_verifier, label);
  }
}
