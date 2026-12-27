import type { Request } from 'express';

// Cookies of the browser sign-in. Over HTTPS they carry the __Host- prefix,
// which browsers only accept when it is Secure, has Path=/ and no Domain: no
// sibling subdomain or plain-HTTP response can plant or overwrite them. Over
// plain HTTP (local use, a port-forwarded Docker server) the prefix is not
// possible, so the bare name and a narrow path stay.
interface CookieKind {
  bare: string;
  barePath: string;
  sameSite: 'Strict' | 'Lax';
}

// Ties the sign-in page's steps to one browser. Strict: it is only ever sent
// from the server's own pages.
const NATIVE: CookieKind = {
  bare: 'amadeus_native',
  barePath: '/auth/native',
  sameSite: 'Strict',
};
// Carries the OAuth state across the round trip to a provider. Lax, because
// the provider's redirect back is a cross-site navigation, which Strict
// cookies do not accompany.
const OAUTH: CookieKind = {
  bare: 'amadeus_oauth',
  barePath: '/auth/callback',
  sameSite: 'Lax',
};

export function isSecureRequest(req: Request): boolean {
  return req.secure || req.headers['x-forwarded-proto'] === 'https';
}

function nameOf(kind: CookieKind, secure: boolean): string {
  return secure ? `__Host-${kind.bare}` : kind.bare;
}

// Only the cookie of this request's kind is read: a bare-named cookie sent
// over HTTPS is not the one this server set, and is ignored.
function read(kind: CookieKind, req: Request): string | undefined {
  const name = nameOf(kind, isSecureRequest(req));
  for (const part of (req.headers.cookie ?? '').split(';')) {
    const [key, ...value] = part.trim().split('=');
    if (key === name) return value.join('=');
  }
  return undefined;
}

function header(
  kind: CookieKind,
  req: Request,
  value: string,
  maxAge: number,
): string {
  const secure = isSecureRequest(req);
  return (
    `${nameOf(kind, secure)}=${value}; Path=${secure ? '/' : kind.barePath}; ` +
    `Max-Age=${maxAge}; HttpOnly; SameSite=${kind.sameSite}${secure ? '; Secure' : ''}`
  );
}

export const nativeCookieName = (secure: boolean) => nameOf(NATIVE, secure);
export const readNativeCookie = (req: Request) => read(NATIVE, req);
export const nativeCookieHeader = (
  req: Request,
  value: string,
  maxAge: number,
) => header(NATIVE, req, value, maxAge);
export const readOAuthCookie = (req: Request) => read(OAUTH, req);
export const oauthCookieHeader = (
  req: Request,
  value: string,
  maxAge: number,
) => header(OAUTH, req, value, maxAge);
