import { resolveListenHost } from './listen-host';

describe('resolveListenHost', () => {
  it.each([undefined, ''])(
    'defaults to loopback when the token is %p',
    (token) => {
      expect(resolveListenHost({ AMADEUS_TASKS_TOKEN: token }, false)).toBe(
        '127.0.0.1',
      );
    },
  );

  it('keeps authenticated deployments reachable by default', () => {
    expect(
      resolveListenHost({ AMADEUS_TASKS_TOKEN: 'test-token' }, false),
    ).toBe('0.0.0.0');
  });

  it.each(['127.0.0.1', '::1', 'localhost'])(
    'allows first-run loopback host %s',
    (host) => {
      expect(resolveListenHost({ AMADEUS_BIND_HOST: host }, false)).toBe(host);
    },
  );

  it.each([
    '127.0.0.1',
    '::1',
    'localhost',
    '0.0.0.0',
    '::',
    'backend.example.test',
  ])('uses explicit host %s with a service token', (host) => {
    expect(
      resolveListenHost(
        { AMADEUS_BIND_HOST: host, AMADEUS_TASKS_TOKEN: 'test-token' },
        false,
      ),
    ).toBe(host);
  });

  it.each(['0.0.0.0', '::', 'backend.example.test', ' localhost '])(
    'refuses first-run non-loopback host without a service token %s',
    (host) => {
      for (const token of [undefined, '']) {
        expect(() =>
          resolveListenHost(
            { AMADEUS_BIND_HOST: host, AMADEUS_TASKS_TOKEN: token },
            false,
          ),
        ).toThrow(
          'Declare the owner with AMADEUS_OWNER_USERNAME and AMADEUS_OWNER_PASSWORD_HASH (hash: node dist/cli/hash-password), set AMADEUS_TASKS_TOKEN, or set AMADEUS_BIND_HOST to 127.0.0.1, ::1, or localhost.',
        );
      }
    },
  );

  it.each(['0.0.0.0', '::', 'backend.example.test'])(
    'allows explicit host %s after account setup without a service token',
    (host) => {
      expect(resolveListenHost({ AMADEUS_BIND_HOST: host }, true)).toBe(host);
    },
  );

  it('keeps the default loopback after account setup', () => {
    expect(resolveListenHost({}, true)).toBe('127.0.0.1');
  });

  it.each([
    { AMADEUS_BIND_HOST: '', AMADEUS_TASKS_TOKEN: '', expected: '127.0.0.1' },
    {
      AMADEUS_BIND_HOST: '',
      AMADEUS_TASKS_TOKEN: 'test-token',
      expected: '0.0.0.0',
    },
  ])('treats an empty host as unset ($expected)', ({ expected, ...env }) => {
    expect(resolveListenHost(env, false)).toBe(expected);
  });
});
