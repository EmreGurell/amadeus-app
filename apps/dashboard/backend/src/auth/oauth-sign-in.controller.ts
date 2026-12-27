import {
  Controller,
  Get,
  NotFoundException,
  Param,
  Query,
  Req,
  Res,
} from '@nestjs/common';
import type { Request, Response } from 'express';
import { randomBytes } from 'node:crypto';
import { PublicRoute } from '../devices/auth-identity';
import { errorPage, expiredPage, pageHeaders } from './native-login-page';
import {
  oauthCookieHeader,
  readNativeCookie,
  readOAuthCookie,
} from './native-cookie';
import {
  OAuthSignInError,
  OAuthSignInService,
  type OAuthFailure,
} from './oauth-sign-in.service';

const FLOW_COOKIE_SECONDS = 600;

const MESSAGES: Record<OAuthFailure, string> = {
  denied: 'Giriş iptal edildi. Amadeus’a dön ve yeniden dene.',
  not_linked:
    'Bu hesap bu sunucudaki Amadeus hesabına bağlı değil. Parolanla giriş yap, Ayarlar’dan hesabı bağla, sonra yeniden dene.',
  expired:
    'Bu giriş isteğinin süresi doldu. Amadeus’a dön ve girişi oradan yeniden başlat.',
  failed: 'Giriş tamamlanamadı. Amadeus’a dön ve yeniden dene.',
};

function sendPage(
  res: Response,
  status: number,
  html: (nonce: string) => string,
  nonce: string,
) {
  res.set(pageHeaders(nonce));
  res.status(status).send(html(nonce));
}

// S4: sign in with a provider whose client belongs to this server. Public:
// the person has no session here yet; the pending desktop sign-in (cookie)
// and the OAuth state (second cookie) tie the steps to one browser.
@Controller()
export class OAuthSignInController {
  constructor(private readonly oauth: OAuthSignInService) {}

  @PublicRoute()
  @Get('auth/native/oauth/:provider/start')
  start(
    @Param('provider') provider: string,
    @Req() req: Request,
    @Res() res: Response,
  ) {
    res.setHeader('Cache-Control', 'no-store');
    try {
      const { url, state } = this.oauth.start(provider, readNativeCookie(req));
      res.setHeader(
        'Set-Cookie',
        oauthCookieHeader(req, state, FLOW_COOKIE_SECONDS),
      );
      res.redirect(302, url);
    } catch (error) {
      if (error instanceof NotFoundException) throw error;
      const nonce = randomBytes(16).toString('base64');
      sendPage(res, 410, (n) => expiredPage(n), nonce);
    }
  }

  @PublicRoute()
  @Get('auth/callback')
  async callback(
    @Query() query: { code?: unknown; state?: unknown; error?: unknown },
    @Req() req: Request,
    @Res() res: Response,
  ) {
    // The state is spent whatever happens: the cookie goes with it.
    res.setHeader('Set-Cookie', oauthCookieHeader(req, '', 0));
    try {
      const redirect = await this.oauth.callback(query, readOAuthCookie(req));
      res.setHeader('Cache-Control', 'no-store');
      res.setHeader('Referrer-Policy', 'no-referrer');
      res.redirect(302, redirect);
    } catch (error) {
      const reason =
        error instanceof OAuthSignInError ? error.reason : 'failed';
      const nonce = randomBytes(16).toString('base64');
      sendPage(
        res,
        reason === 'expired' ? 410 : 403,
        (n) => errorPage(n, MESSAGES[reason]),
        nonce,
      );
    }
  }
}
