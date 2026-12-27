import type { LookupFunction } from 'node:net';
import {
  BlockedAddressError,
  createSafeLookup,
  HttpUrlFetcher,
  InvalidUrlError,
  isPublicAddress,
  normalizeSourceUrl,
  readBoundedResponse,
  type AddressResolver,
  type UrlFetchResult,
} from './url-fetch';
import { EventEmitter } from 'node:events';
import type { ClientRequest, IncomingMessage } from 'node:http';

describe('URL address validation', () => {
  it.each([
    ['0.0.0.0', false],
    ['0.255.255.255', false],
    ['1.0.0.0', true],
    ['10.0.0.0', false],
    ['10.255.255.255', false],
    ['100.63.255.255', true],
    ['100.64.0.0', false],
    ['100.127.255.255', false],
    ['100.128.0.0', true],
    ['127.0.0.0', false],
    ['127.255.255.255', false],
    ['169.253.255.255', true],
    ['169.254.0.0', false],
    ['169.254.255.255', false],
    ['169.255.0.0', true],
    ['172.15.255.255', true],
    ['172.16.0.0', false],
    ['172.31.255.255', false],
    ['172.32.0.0', true],
    ['192.0.0.0', false],
    ['192.0.0.255', false],
    ['192.0.1.0', true],
    ['192.0.2.0', false],
    ['192.0.2.255', false],
    ['192.0.3.0', true],
    ['192.167.255.255', true],
    ['192.168.0.0', false],
    ['192.168.255.255', false],
    ['192.169.0.0', true],
    ['198.17.255.255', true],
    ['198.18.0.0', false],
    ['198.19.255.255', false],
    ['198.20.0.0', true],
    ['198.51.99.255', true],
    ['198.51.100.0', false],
    ['198.51.100.255', false],
    ['198.51.101.0', true],
    ['203.0.112.255', true],
    ['203.0.113.0', false],
    ['203.0.113.255', false],
    ['203.0.114.0', true],
    ['223.255.255.255', true],
    ['224.0.0.0', false],
    ['239.255.255.255', false],
    ['240.0.0.0', false],
    ['255.255.255.255', false],
  ])('checks IPv4 boundary %s', (address, expected) => {
    expect(isPublicAddress(address)).toBe(expected);
  });

  it.each([
    ['::', false],
    ['::1', false],
    ['::2', true],
    ['fbff::1', true],
    ['fc00::', false],
    ['fdff:ffff::', false],
    ['fe00::', true],
    ['fe7f:ffff::', true],
    ['fe80::', false],
    ['febf:ffff::', false],
    ['fec0::', true],
    ['feff::', true],
    ['ff00::', false],
    ['ffff::', false],
    ['2001:db7:ffff::', true],
    ['2001:db8::', false],
    ['2001:db8:ffff:ffff:ffff:ffff:ffff:ffff', false],
    ['2001:db9::', true],
    ['::ffff:8.8.8.8', true],
    ['::ffff:127.0.0.1', false],
    ['::ffff:7f00:1', false],
    ['::ffff:10.255.255.255', false],
    ['64:ff9b::8.8.8.8', true],
    ['64:ff9b::192.168.1.1', false],
  ])('checks IPv6 and mapped boundary %s', (address, expected) => {
    expect(isPublicAddress(address)).toBe(expected);
  });

  it.each([
    ['127.1', false],
    ['2130706433', false],
    ['0177.0.0.1', false],
    ['0x7f000001', false],
    ['0x08080808', true],
  ])('normalizes unusual IPv4 spelling %s', (address, expected) => {
    expect(isPublicAddress(address)).toBe(expected);
  });

  it('normalizes accepted URLs and rejects credentials, protocols, length, and direct private IPs', () => {
    expect(normalizeSourceUrl('https://example.com/path/?q=one#part')).toBe(
      'https://example.com/path?q=one',
    );
    expect(normalizeSourceUrl('https://example.com/#part')).toBe('https://example.com');
    expect(() => normalizeSourceUrl('file:///etc/passwd')).toThrow(InvalidUrlError);
    expect(() => normalizeSourceUrl('https://user:pass@example.com/')).toThrow(InvalidUrlError);
    expect(() => normalizeSourceUrl('https://@example.com/')).toThrow(InvalidUrlError);
    expect(() => normalizeSourceUrl(`https://example.com/${'a'.repeat(2_050)}`)).toThrow(InvalidUrlError);
    for (const address of ['127.1', '2130706433', '[::1]', '0x7f000001']) {
      expect(() => normalizeSourceUrl(`http://${address}/`)).toThrow(BlockedAddressError);
    }
  });

  it('uses a slash-insensitive, lowercase-host URL key', () => {
    expect(normalizeSourceUrl('https://A.COM/x')).toBe('https://a.com/x');
    expect(normalizeSourceUrl('https://a.com/x/')).toBe('https://a.com/x');
  });
});

describe('safe DNS lookup and manual redirects', () => {
  it('rejects a lookup result when any resolved address is private', async () => {
    const resolve: AddressResolver = async () => [
      { address: '8.8.8.8', family: 4 },
      { address: '192.168.1.2', family: 4 },
    ];
    await expectLookupError(createSafeLookup(resolve), 'example.com', BlockedAddressError);
  });

  it('returns all checked public results when the request asks for all addresses', async () => {
    const addresses = [
      { address: '8.8.8.8', family: 4 },
      { address: '2606:4700:4700::1111', family: 6 },
    ];
    const lookup = createSafeLookup(async () => addresses);
    const result = await new Promise<Array<{ address: string; family: number }>>((resolve, reject) => {
      (lookup as LookupFunction)('example.com', { all: true }, (error, values) => {
        if (error) reject(error);
        else resolve(values as Array<{ address: string; family: number }>);
      });
    });
    expect(result).toEqual(addresses);
  });

  it('maps unresolved hostnames to invalid addresses without network access', async () => {
    const resolver: AddressResolver = async () => {
      throw Object.assign(new Error('not found'), { code: 'ENOTFOUND' });
    };
    await expectLookupError(createSafeLookup(resolver), 'missing.example', InvalidUrlError);
  });

  it('follows a safe redirect chain and rechecks each redirected address', async () => {
    const requests: string[] = [];
    const transport = async (url: string, lookup: LookupFunction): Promise<UrlFetchResult> => {
      await resolveLookup(lookup, new URL(url).hostname);
      requests.push(url);
      if (requests.length === 1) {
        return { statusCode: 302, headers: { location: 'https://redirected.example/next' }, body: Buffer.alloc(0) };
      }
      return { statusCode: 200, headers: { 'content-type': 'text/plain' }, body: Buffer.from('ok') };
    };
    const fetcher = new HttpUrlFetcher(
      transport as ConstructorParameters<typeof HttpUrlFetcher>[0],
      async () => [{ address: '93.184.216.34', family: 4 }],
    );

    await expect(fetcher.fetch('https://example.com/start')).resolves.toMatchObject({ statusCode: 200 });
    expect(requests).toEqual(['https://example.com/start', 'https://redirected.example/next']);

    const connected: string[] = [];
    const privateRedirect = async (url: string, lookup: LookupFunction): Promise<UrlFetchResult> => {
      await resolveLookup(lookup, new URL(url).hostname);
      connected.push(url);
      return { statusCode: 302, headers: { location: 'https://private.example/private' }, body: Buffer.alloc(0) };
    };
    const blocked = new HttpUrlFetcher(
      privateRedirect as ConstructorParameters<typeof HttpUrlFetcher>[0],
      async (hostname) => [{
        address: hostname === 'private.example' ? '10.1.2.3' : '93.184.216.34',
        family: 4,
      }],
    );
    await expect(blocked.fetch('https://example.com/start')).rejects.toThrow(BlockedAddressError);
    expect(connected).toEqual(['https://example.com/start']);
  });

  it('preserves trailing slashes while following redirects and resolving relative locations', async () => {
    const requests: string[] = [];
    const transport = async (url: string): Promise<UrlFetchResult> => {
      requests.push(url);
      if (url === 'https://example.com/docs') {
        return { statusCode: 301, headers: { location: '/docs/' }, body: Buffer.alloc(0) };
      }
      if (url === 'https://example.com/docs/') {
        return { statusCode: 302, headers: { location: 'next' }, body: Buffer.alloc(0) };
      }
      return { statusCode: 200, headers: { 'content-type': 'text/plain' }, body: Buffer.from('ok') };
    };
    const fetcher = new HttpUrlFetcher(
      transport as ConstructorParameters<typeof HttpUrlFetcher>[0],
      async () => [{ address: '93.184.216.34', family: 4 }],
    );

    await expect(fetcher.fetch('https://example.com/docs#section')).resolves.toMatchObject({
      statusCode: 200,
    });
    expect(requests).toEqual([
      'https://example.com/docs',
      'https://example.com/docs/',
      'https://example.com/docs/next',
    ]);
  });

  it('rejects non-HTTP redirects and redirect chains beyond five hops', async () => {
    const invalidRedirect = new HttpUrlFetcher((async () => ({
      statusCode: 302,
      headers: { location: 'gopher://example.com/' },
      body: Buffer.alloc(0),
    })) as ConstructorParameters<typeof HttpUrlFetcher>[0]);
    await expect(invalidRedirect.fetch('https://example.com')).rejects.toThrow(InvalidUrlError);

    let count = 0;
    const endless = new HttpUrlFetcher((async () => {
      count += 1;
      return { statusCode: 302, headers: { location: `/r${count}` }, body: Buffer.alloc(0) };
    }) as ConstructorParameters<typeof HttpUrlFetcher>[0]);
    await expect(endless.fetch('https://example.com')).rejects.toThrow('Yönlendirme sınırı aşıldı');
    expect(count).toBe(6);
  });
});

describe('discarding unused HTTP response bodies', () => {
  it.each([
    [404, 'text/html', 404],
    [200, 'image/png', 200],
  ])('closes a never-ending %s response with %s MIME', async (statusCode, mime, expectedStatus) => {
    const response = Object.assign(new EventEmitter(), {
      statusCode,
      headers: { 'content-type': mime },
      resume: jest.fn(),
      destroy: jest.fn(),
    }) as unknown as IncomingMessage;
    const request = { destroy: jest.fn() } as unknown as ClientRequest;

    const result = await new Promise<UrlFetchResult>((resolve, reject) => {
      readBoundedResponse(response, request, resolve, reject);
    });

    expect(result).toEqual({ statusCode: expectedStatus, headers: response.headers, body: Buffer.alloc(0) });
    expect(response.resume).not.toHaveBeenCalled();
    expect(response.destroy).toHaveBeenCalledTimes(1);
    expect(request.destroy).toHaveBeenCalledTimes(1);
  });
});

async function expectLookupError(
  lookup: LookupFunction,
  hostname: string,
  expected: new (...args: never[]) => Error,
): Promise<void> {
  await expect(
    new Promise<void>((resolve, reject) => {
      lookup(hostname, {}, (error) => (error ? reject(error) : resolve()));
    }),
  ).rejects.toThrow(expected);
}

function resolveLookup(lookup: LookupFunction, hostname: string): Promise<void> {
  return new Promise((resolve, reject) => {
    lookup(hostname, {}, (error) => (error ? reject(error) : resolve()));
  });
}
