import type { Request, Response } from 'express';
import {
  allowedHostnames,
  hostIsAllowed,
  hostValidationMiddleware,
  parseHostAuthority,
  phoneHost,
} from './host-validation';

describe('HTTP Host authority parser', () => {
  it.each([
    ['localhost:3100', 'localhost'],
    ['LOCALHOST', 'localhost'],
    ['127.0.0.1:3100', '127.0.0.1'],
    ['[::1]:3100', '::1'],
    ['[0:0:0:0:0:0:0:1]', '::1'],
    ['api.example:443', 'api.example'],
    ['[2001:db8::1]:65535', '2001:db8::1'],
  ])('parses %s as %s', (authority, hostname) => {
    expect(parseHostAuthority(authority)).toBe(hostname);
  });

  it.each([
    undefined,
    null,
    [],
    ['localhost'],
    '',
    ' localhost',
    'localhost ',
    'localhost\n',
    'localhost\r\nevil.example',
    'local\thost',
    'localhost:',
    'localhost:abc',
    'localhost:-1',
    'localhost:65536',
    'localhost:80:90',
    'localhost,evil.example',
    'localhost/evil',
    'localhost\\evil',
    'http://localhost',
    'user@localhost',
    'localhost?x',
    'localhost#x',
    'local%68ost',
    '[localhost]',
    '[127.0.0.1]:3100',
    '::1',
    '::1:3100',
    '[::1',
    '[::1]]',
    '[::1]evil',
    '[::1]:',
    '[::1]:65536',
    '[::1%lo0]',
    '[]',
    '.',
    '..',
    '-bad.example',
    'bad-.example',
    'bad..example',
    'bad_name.example',
    `${'a'.repeat(64)}.example`,
    `${'a'.repeat(63)}.${'b'.repeat(63)}.${'c'.repeat(63)}.${'d'.repeat(63)}`,
  ])('rejects malformed authority %p', (authority) => {
    expect(parseHostAuthority(authority)).toBeNull();
  });
});

describe('Host policy', () => {
  it.each(['127.0.0.1', '::1', 'localhost', 'LOCALHOST'])(
    'restricts loopback bind %s',
    (bind) => {
      const allowed = allowedHostnames(bind, 'evil.example');
      for (const authority of [
        'localhost:3100',
        '127.0.0.1:3100',
        '[::1]:3100',
      ]) {
        expect(hostIsAllowed(authority, allowed)).toBe(true);
      }
      for (const authority of [
        'evil.example',
        '127.0.0.1.evil.example',
        'localhost.evil.example',
        '127.1',
        '127.0.0.2',
        '[::ffff:127.0.0.1]',
        '[localhost]',
      ]) {
        expect(hostIsAllowed(authority, allowed)).toBe(false);
      }
    },
  );

  it('uses exact case-insensitive declared public hostnames on a network bind', () => {
    const allowed = allowedHostnames(
      '0.0.0.0',
      'API.example, other.example, 127.0.0.1, ::1',
    );
    for (const authority of [
      'api.example:3100',
      'API.EXAMPLE:443',
      'other.example',
      '127.0.0.1:3100',
      '[::1]:3100',
    ]) {
      expect(hostIsAllowed(authority, allowed)).toBe(true);
    }
    for (const authority of [
      'evil.example',
      'api.example.evil.example',
      'localhost',
      'sub.api.example',
    ]) {
      expect(hostIsAllowed(authority, allowed)).toBe(false);
    }
  });

  it.each([undefined, '', ' '])(
    'refuses a network bind without an allowlist (%p)',
    (configured) => {
      expect(() => allowedHostnames('0.0.0.0', configured)).toThrow(
        /without AMADEUS_PUBLIC_HOSTS.*AMADEUS_BIND_HOST=127\.0\.0\.1/,
      );
      expect(() => allowedHostnames('::', configured)).toThrow(
        'AMADEUS_PUBLIC_HOSTS',
      );
    },
  );

  it('does not need the allowlist on a loopback bind', () => {
    expect(allowedHostnames('127.0.0.1', undefined)).toEqual(
      new Set(['localhost', '127.0.0.1', '::1']),
    );
  });

  it.each([
    'api.example:3100',
    'https://api.example',
    '*.example',
    'api.example,,other.example',
    '[::1]:3100',
    'api.example,',
    'user@api.example',
  ])('refuses invalid configuration %s', (configured) => {
    expect(() => allowedHostnames('0.0.0.0', configured)).toThrow(
      'AMADEUS_PUBLIC_HOSTS',
    );
  });
});

describe('Host middleware before authentication', () => {
  function invoke(host: string | undefined, rawHeaders?: string[]) {
    const middleware = hostValidationMiddleware('127.0.0.1');
    const req = {
      headers: { host, 'x-forwarded-host': 'localhost:3100' },
      rawHeaders: rawHeaders ?? (host === undefined ? [] : ['Host', host]),
    } as unknown as Request;
    const res = { status: jest.fn().mockReturnThis(), json: jest.fn() };
    const auth = jest.fn();
    middleware(req, res as unknown as Response, auth);
    return { res, auth };
  }

  it.each([
    'evil.example',
    '127.0.0.1.evil.example',
    'localhost:',
    '[localhost]',
    'user@localhost',
    undefined,
  ])(
    'rejects %p before calling auth, regardless of forwarded hostname',
    (host) => {
      const { res, auth } = invoke(host);
      expect(res.status).toHaveBeenCalledWith(400);
      expect(res.json).toHaveBeenCalledWith({
        statusCode: 400,
        message: 'Invalid Host header',
      });
      expect(auth).not.toHaveBeenCalled();
    },
  );

  it.each(['localhost:3100', '127.0.0.1:3100', '[::1]:3100'])(
    'continues to authentication for %s',
    (host) => {
      const { res, auth } = invoke(host);
      expect(auth).toHaveBeenCalledTimes(1);
      expect(res.status).not.toHaveBeenCalled();
    },
  );

  it('rejects duplicate Host headers even if Node exposes only the first value', () => {
    const { res, auth } = invoke('localhost:3100', [
      'Host',
      'localhost:3100',
      'hOsT',
      'evil.example',
    ]);
    expect(res.status).toHaveBeenCalledWith(400);
    expect(auth).not.toHaveBeenCalled();
  });
});

describe('The phone\'s name (AMADEUS_PHONE_HOST)', () => {
  it('takes one plain DNS name and ignores anything else', () => {
    expect(phoneHost(' Mac.Tail1.ts.net ')).toBe('mac.tail1.ts.net');
    for (const bad of [
      undefined,
      '',
      'mac',
      '10.0.0.1',
      'a.ts.net:443',
      'https://a.ts.net',
      'a.ts.net,b.ts.net',
      '*.ts.net',
      'a.ts.net.',
      'a.ts.net\nb',
    ]) {
      expect(phoneHost(bad)).toBeNull();
    }
  });

  it('serves the phone on a loopback bind, without the sign-in routes', () => {
    const call = (host: string, url: string, phone: string | null) => {
      const res = { status: jest.fn().mockReturnThis(), json: jest.fn() };
      const next = jest.fn();
      hostValidationMiddleware('127.0.0.1', undefined, phone)(
        { url, headers: { host }, rawHeaders: ['Host', host] } as Request,
        res as unknown as Response,
        next,
      );
      return next.mock.calls.length ? 200 : (res.status.mock.calls[0] as [number])[0];
    };
    const phone = 'mac.tail1.ts.net';
    expect(call(phone, '/devices/enroll', phone)).toBe(200);
    expect(call(phone, '/gateway/v1/meta', phone)).toBe(200);
    expect(call(phone, '/authors', phone)).toBe(200);
    for (const url of ['/auth/login', '/AUTH/status', '//auth/login', '/auth?x', '/auth']) {
      expect(call(phone, url, phone)).toBe(403);
    }
    expect(call('localhost:3100', '/auth/login', phone)).toBe(200);
    expect(call(phone, '/devices', null)).toBe(400);
    expect(call('evil.ts.net', '/devices', phone)).toBe(400);
  });
});
