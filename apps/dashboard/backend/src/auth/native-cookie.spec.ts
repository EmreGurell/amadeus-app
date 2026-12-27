import type { Request } from 'express';
import {
  isSecureRequest,
  nativeCookieHeader,
  nativeCookieName,
  readNativeCookie,
} from './native-cookie';

const req = (headers: Record<string, string> = {}, secure = false): Request =>
  ({ headers, secure }) as unknown as Request;

describe('native sign-in cookie', () => {
  it('uses the __Host- form over HTTPS: Secure, Path=/, no Domain', () => {
    for (const request of [
      req({}, true),
      req({ 'x-forwarded-proto': 'https' }),
    ]) {
      expect(isSecureRequest(request)).toBe(true);
      expect(nativeCookieHeader(request, 'v', 600)).toBe(
        '__Host-amadeus_native=v; Path=/; Max-Age=600; HttpOnly; SameSite=Strict; Secure',
      );
    }
    expect(nativeCookieName(true)).toBe('__Host-amadeus_native');
  });

  it('keeps the narrow bare form over plain HTTP', () => {
    expect(isSecureRequest(req({ 'x-forwarded-proto': 'http' }))).toBe(false);
    expect(nativeCookieHeader(req(), 'v', 600)).toBe(
      'amadeus_native=v; Path=/auth/native; Max-Age=600; HttpOnly; SameSite=Strict',
    );
  });

  it('reads only the cookie of the request kind', () => {
    const jar = 'amadeus_native=bare; __Host-amadeus_native=host; x=1';
    expect(readNativeCookie(req({ cookie: jar }))).toBe('bare');
    expect(readNativeCookie(req({ cookie: jar }, true))).toBe('host');
    expect(
      readNativeCookie(req({ cookie: 'amadeus_native=bare' }, true)),
    ).toBeUndefined();
    expect(readNativeCookie(req({ cookie: 'v=a=b; amadeus_native=a=b' }))).toBe(
      'a=b',
    );
    expect(readNativeCookie(req())).toBeUndefined();
  });
});
