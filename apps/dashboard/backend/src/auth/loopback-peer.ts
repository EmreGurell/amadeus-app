import { isIP } from 'node:net';
import type { IncomingHttpHeaders } from 'node:http';

const PROXY_HEADERS = new Set([
  'forwarded',
  'x-forwarded-for',
  'x-forwarded-host',
  'x-forwarded-proto',
  'x-real-ip',
]);

export function hasProxyHeaders(headers: IncomingHttpHeaders): boolean {
  // Presence alone is disqualifying; even empty or loopback values are untrusted.
  return Object.keys(headers).some((name) =>
    PROXY_HEADERS.has(name.toLowerCase()),
  );
}

export function isLoopbackPeer(address: string | undefined): boolean {
  if (!address) return false;
  const normalized = address.toLowerCase();
  if (normalized === '::1') return true;
  const ipv4 = normalized.startsWith('::ffff:')
    ? normalized.slice('::ffff:'.length)
    : normalized;
  // IPv4 loopback is the entire 127/8 network, including mapped sockets.
  return isIP(ipv4) === 4 && ipv4.startsWith('127.');
}
