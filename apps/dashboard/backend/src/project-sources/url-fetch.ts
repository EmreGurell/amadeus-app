import { lookup as dnsLookup } from 'node:dns';
import { isIP } from 'node:net';
import type { LookupFunction } from 'node:net';
import { Agent as HttpAgent, request as httpRequest } from 'node:http';
import type { ClientRequest } from 'node:http';
import { Agent as HttpsAgent, request as httpsRequest } from 'node:https';
import type { IncomingHttpHeaders, IncomingMessage } from 'node:http';

export const URL_FETCHER = Symbol('URL_FETCHER');

const MAX_URL_LENGTH = 2_048;
const MAX_REDIRECTS = 5;
const REQUEST_TIMEOUT_MS = 15_000;
const MAX_BODY_BYTES = 5 * 1024 * 1024;
const MAX_PDF_BYTES = 10 * 1024 * 1024;
export const SUPPORTED_URL_MIMES = new Set([
  'text/html',
  'application/xhtml+xml',
  'text/plain',
  'text/markdown',
  'application/json',
  'text/xml',
  'application/xml',
  'application/pdf',
]);
const ACCEPT_HEADER =
  'text/html,text/plain,text/markdown,application/json,application/xml,application/pdf;q=0.9,*/*;q=0.1';

export interface UrlFetchResult {
  statusCode: number;
  headers: IncomingHttpHeaders;
  body: Buffer;
}

export interface UrlFetcher {
  fetch(url: string): Promise<UrlFetchResult>;
}

export class InvalidUrlError extends Error {
  constructor(message = 'Geçersiz adres') {
    super(message);
    this.name = 'InvalidUrlError';
  }
}

export class BlockedAddressError extends Error {
  constructor() {
    super('Bu adres engellendi');
    this.name = 'BlockedAddressError';
  }
}

export class UrlFetchError extends Error {
  constructor(
    message: string,
    readonly reason: 'timeout' | 'too_large' | 'unavailable' = 'unavailable',
    readonly sizeBytes = 0,
  ) {
    super(message);
    this.name = 'UrlFetchError';
  }
}

export function normalizeSourceUrl(value: unknown): string {
  const parsed = parseSourceUrl(value);
  const pathname = parsed.pathname.replace(/\/+$/u, '');
  return `${parsed.origin}${pathname}${parsed.search}`;
}

export function sourceRequestUrl(value: unknown): string {
  return parseSourceUrl(value).toString();
}

function parseSourceUrl(value: unknown): URL {
  if (typeof value !== 'string' || value.length > MAX_URL_LENGTH) {
    throw new InvalidUrlError();
  }

  let parsed: URL;
  try {
    parsed = new URL(value);
  } catch {
    throw new InvalidUrlError();
  }
  if (
    (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') ||
    parsed.username.length > 0 ||
    parsed.password.length > 0 ||
    parsed.hostname.length === 0
  ) {
    throw new InvalidUrlError();
  }
  if (hasUserInfoDelimiter(value)) throw new InvalidUrlError();

  parsed.hash = '';
  const hostname = hostnameWithoutBrackets(parsed.hostname);
  if (isIP(hostname) !== 0 && !isPublicAddress(hostname)) {
    throw new BlockedAddressError();
  }
  return parsed;
}

export function isPublicAddress(address: string): boolean {
  const ip = canonicalIP(address);
  if (!ip) return false;
  if (ip.family === 4) return isPublicIPv4(ip.bytes);

  const bytes = ip.bytes;
  if (isIPv4Mapped(bytes)) {
    return isPublicIPv4(bytes.subarray(12));
  }
  if (isIPv4Translation(bytes)) {
    return isPublicIPv4(bytes.subarray(12));
  }

  if (bytes.every((byte) => byte === 0)) return false; // ::
  if (bytes.slice(0, 15).every((byte) => byte === 0) && bytes[15] === 1) {
    return false; // ::1
  }
  if ((bytes[0] & 0xfe) === 0xfc) return false; // fc00::/7
  if (bytes[0] === 0xfe && (bytes[1] & 0xc0) === 0x80) return false; // fe80::/10
  if (bytes[0] === 0xff) return false; // ff00::/8
  if (
    bytes[0] === 0x20 &&
    bytes[1] === 0x01 &&
    bytes[2] === 0x0d &&
    bytes[3] === 0xb8
  ) {
    return false; // 2001:db8::/32
  }
  return true;
}

export type AddressResolver = (
  hostname: string,
) => Promise<Array<{ address: string; family: number }>>;

export function createSafeLookup(
  resolve: AddressResolver = resolveAllAddresses,
): LookupFunction {
  return (hostname, options, callback) => {
    void resolve(hostname)
      .then((addresses) => {
        if (addresses.length === 0) {
          callback(new InvalidUrlError(), '');
          return;
        }
        if (addresses.some(({ address }) => !isPublicAddress(address))) {
          callback(new BlockedAddressError(), '');
          return;
        }
        if (options?.all) {
          callback(null, addresses);
          return;
        }
        callback(null, addresses[0].address, addresses[0].family);
      })
      .catch((error: unknown) => {
        const code =
          error instanceof Error && 'code' in error
            ? String(error.code)
            : '';
        const resolvedError =
          code === 'ENOTFOUND' || code === 'EAI_AGAIN'
            ? new InvalidUrlError()
            : error instanceof Error
              ? error
              : new Error('Adres çözümlenemedi');
        callback(resolvedError as NodeJS.ErrnoException, '');
      });
  };
}

export class HttpUrlFetcher implements UrlFetcher {
  constructor(
    private readonly transport: typeof requestOnce = requestOnce,
    private readonly resolver: AddressResolver = resolveAllAddresses,
  ) {}

  async fetch(input: string): Promise<UrlFetchResult> {
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), REQUEST_TIMEOUT_MS);
    let currentUrl = sourceRequestUrl(input);
    try {
      for (let redirects = 0; ; redirects += 1) {
        const response = await this.transport(
          currentUrl,
          createSafeLookup(this.resolver),
          controller.signal,
        );
        const location = response.headers.location;
        if (
          response.statusCode >= 300 &&
          response.statusCode < 400 &&
          typeof location === 'string' &&
          location.length > 0
        ) {
          if (redirects >= MAX_REDIRECTS) {
            throw new UrlFetchError('Yönlendirme sınırı aşıldı');
          }
          let next: URL;
          try {
            next = new URL(location, currentUrl);
          } catch {
            throw new InvalidUrlError();
          }
          currentUrl = sourceRequestUrl(next.toString());
          continue;
        }
        return response;
      }
    } catch (error) {
      if (
        error instanceof InvalidUrlError ||
        error instanceof BlockedAddressError ||
        error instanceof UrlFetchError
      ) {
        throw error;
      }
      if (controller.signal.aborted) {
        throw new UrlFetchError('Zaman aşımı', 'timeout');
      }
      const code =
        error instanceof Error && 'code' in error ? String(error.code) : '';
      if (code === 'ENOTFOUND' || code === 'EAI_AGAIN') {
        throw new InvalidUrlError();
      }
      throw new UrlFetchError('Adres alınamadı');
    } finally {
      clearTimeout(timeout);
    }
  }
}

async function requestOnce(
  value: string,
  lookup: LookupFunction,
  signal: AbortSignal,
): Promise<UrlFetchResult> {
  const url = new URL(value);
  const request = url.protocol === 'https:' ? httpsRequest : httpRequest;
  return new Promise((resolve, reject) => {
    const req = request(
      url,
      {
        method: 'GET',
        headers: {
          Accept: ACCEPT_HEADER,
          'Accept-Encoding': 'identity',
          'User-Agent': 'AmadeusSources/1.0',
        },
        agent: url.protocol === 'https:' ? new HttpsAgent() : new HttpAgent(),
        lookup,
        signal,
      },
      (response) => {
        readBoundedResponse(response, req, resolve, reject);
      },
    );
    req.on('error', reject);
    req.end();
  });
}

export function readBoundedResponse(
  response: IncomingMessage,
  request: ClientRequest,
  resolve: (result: UrlFetchResult) => void,
  reject: (error: Error) => void,
): void {
  const statusCode = response.statusCode ?? 0;
  const headers = response.headers;
  if (
    (statusCode >= 300 && statusCode < 400 && headers.location) ||
    statusCode >= 400
  ) {
    response.destroy();
    request.destroy();
    resolve({ statusCode, headers, body: Buffer.alloc(0) });
    return;
  }

  const mime = contentType(headers).split(';', 1)[0].trim().toLowerCase();
  if (!SUPPORTED_URL_MIMES.has(mime)) {
    response.destroy();
    request.destroy();
    resolve({ statusCode, headers, body: Buffer.alloc(0) });
    return;
  }
  const maxBytes = mime === 'application/pdf' ? MAX_PDF_BYTES : MAX_BODY_BYTES;
  const chunks: Buffer[] = [];
  let receivedBytes = 0;
  response.on('data', (chunk: Buffer | string) => {
    const bytes = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk);
    receivedBytes += bytes.byteLength;
    if (receivedBytes > maxBytes) {
      response.destroy();
      reject(new UrlFetchError('Sayfa çok büyük', 'too_large', receivedBytes));
      return;
    }
    chunks.push(bytes);
  });
  response.on('end', () => {
    resolve({ statusCode, headers, body: Buffer.concat(chunks, receivedBytes) });
  });
  response.on('error', (error) => reject(error));
}

function contentType(headers: IncomingHttpHeaders): string {
  const value = headers['content-type'];
  return Array.isArray(value) ? value[0] ?? '' : (value ?? '');
}

function hostnameWithoutBrackets(hostname: string): string {
  return hostname.startsWith('[') && hostname.endsWith(']')
    ? hostname.slice(1, -1)
    : hostname;
}

function hasUserInfoDelimiter(value: string): boolean {
  const schemeEnd = value.indexOf('://');
  if (schemeEnd === -1) return false;
  const authorityStart = schemeEnd + 3;
  let authorityEnd = authorityStart;
  while (
    authorityEnd < value.length &&
    value[authorityEnd] !== '/' &&
    value[authorityEnd] !== '?' &&
    value[authorityEnd] !== '#'
  ) {
    authorityEnd += 1;
  }
  return value.slice(authorityStart, authorityEnd).includes('@');
}

async function resolveAllAddresses(
  hostname: string,
): Promise<Array<{ address: string; family: number }>> {
  return new Promise((resolve, reject) => {
    dnsLookup(hostname, { all: true, verbatim: true }, (error, addresses) => {
      if (error) reject(error);
      else resolve(addresses);
    });
  });
}

function canonicalIP(
  address: string,
): { family: number; bytes: Buffer } | null {
  const unwrapped = hostnameWithoutBrackets(address);
  let family = isIP(unwrapped);
  let canonical = unwrapped;
  if (family === 0 && /^[0-9a-fx.]+$/iu.test(unwrapped)) {
    try {
      const parsed = new URL(`http://${unwrapped}`);
      canonical = hostnameWithoutBrackets(parsed.hostname);
      family = isIP(canonical);
    } catch {
      return null;
    }
  }
  if (family === 4) {
    return { family, bytes: Buffer.from(canonical.split('.').map(Number)) };
  }
  if (family !== 6) return null;
  return { family, bytes: parseIPv6(canonical) };
}

function parseIPv6(address: string): Buffer {
  let expandedAddress = address;
  const lastColon = expandedAddress.lastIndexOf(':');
  const dotted = expandedAddress.slice(lastColon + 1);
  if (dotted.includes('.')) {
    const ipv4 = dotted.split('.').map(Number);
    const high = ((ipv4[0] << 8) | ipv4[1]).toString(16);
    const low = ((ipv4[2] << 8) | ipv4[3]).toString(16);
    expandedAddress = `${expandedAddress.slice(0, lastColon + 1)}${high}:${low}`;
  }
  const halves = expandedAddress.split('::');
  const left = halves[0] ? halves[0].split(':') : [];
  const right = halves.length > 1 && halves[1] ? halves[1].split(':') : [];
  const all = [...left, ...Array(Math.max(0, 8 - left.length - right.length)).fill('0'), ...right];
  const bytes = Buffer.alloc(16);
  for (let index = 0; index < all.length; index += 1) {
    const word = Number.parseInt(all[index], 16);
    bytes[index * 2] = (word >> 8) & 0xff;
    bytes[index * 2 + 1] = word & 0xff;
  }
  return bytes;
}

function isPublicIPv4(bytes: Uint8Array): boolean {
  const first = bytes[0];
  const second = bytes[1];
  if (
    first === 0 ||
    first === 10 ||
    (first === 100 && second >= 64 && second <= 127) ||
    first === 127 ||
    (first === 169 && second === 254) ||
    (first === 172 && second >= 16 && second <= 31) ||
    (first === 192 && second === 0 && bytes[2] === 0) ||
    (first === 192 && second === 0 && bytes[2] === 2) ||
    (first === 192 && second === 168) ||
    (first === 198 && (second === 18 || second === 19)) ||
    (first === 198 && second === 51 && bytes[2] === 100) ||
    (first === 203 && second === 0 && bytes[2] === 113) ||
    first >= 224
  ) {
    return false;
  }
  return true;
}

function isIPv4Mapped(bytes: Uint8Array): boolean {
  return (
    bytes.subarray(0, 10).every((byte) => byte === 0) &&
    bytes[10] === 0xff &&
    bytes[11] === 0xff
  );
}

function isIPv4Translation(bytes: Uint8Array): boolean {
  return (
    bytes[0] === 0x00 &&
    bytes[1] === 0x64 &&
    bytes[2] === 0xff &&
    bytes[3] === 0x9b &&
    bytes.subarray(4, 12).every((byte) => byte === 0)
  );
}
