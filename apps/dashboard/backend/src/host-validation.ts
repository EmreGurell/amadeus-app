import { isIP } from 'node:net';
import type { RequestHandler } from 'express';

const LOOPBACK_HOSTS = new Set(['localhost', '127.0.0.1', '::1']);
const DNS_NAME =
  /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)*\.?$/i;

/** Parse an HTTP authority without URL parser shortcuts (userinfo, paths, etc.). */
export function parseHostAuthority(value: unknown): string | null {
  if (typeof value !== 'string' || !value || /\s/.test(value)) return null;
  let hostname: string;
  let port: string | undefined;
  if (value.startsWith('[')) {
    const match = /^\[([^\]]+)\](?::([0-9]+))?$/.exec(value);
    if (!match || match[1].includes('%') || isIP(match[1]) !== 6) return null;
    // Canonicalize only after strict IPv6 validation; never resolve DNS.
    hostname = new URL(`http://[${match[1]}]/`).hostname.slice(1, -1);
    port = match[2];
  } else {
    const match = /^([^:]+)(?::([0-9]+))?$/.exec(value);
    if (!match || match[1].length > 253 || !DNS_NAME.test(match[1]))
      return null;
    hostname = match[1].toLowerCase();
    port = match[2];
  }
  if (port !== undefined && (port.length > 5 || Number(port) > 65535))
    return null;
  return hostname;
}

/**
 * The hostnames a request may carry. A loopback bind accepts the loopback
 * names; any other bind must declare its names in AMADEUS_PUBLIC_HOSTS and
 * refuses to start without them (fail closed: no allowlist would mean any
 * Host is served, which is what DNS rebinding relies on).
 */
export function allowedHostnames(
  listenHost: string,
  publicHosts?: string,
): ReadonlySet<string> {
  if (LOOPBACK_HOSTS.has(listenHost.toLowerCase())) return LOOPBACK_HOSTS;
  if (!publicHosts?.trim()) {
    throw new Error(
      `Refusing to start on ${listenHost} without AMADEUS_PUBLIC_HOSTS. ` +
        'A server that is reachable from other machines must declare the exact hostnames ' +
        'its clients use: comma-separated, no ports or schemes, for example ' +
        'AMADEUS_PUBLIC_HOSTS=amadeus.example.com (add localhost,127.0.0.1 for local probes ' +
        'and port-forwarded access). Or set AMADEUS_BIND_HOST=127.0.0.1 to listen on loopback only.',
    );
  }
  const hosts = publicHosts.split(',').map((entry) => {
    const name = entry.trim();
    const authority = isIP(name) === 6 ? `[${name}]` : name;
    const hostname = parseHostAuthority(authority);
    // Configuration contains hostnames, never ports, schemes or wildcards.
    const hostnameOnly =
      isIP(name) === 6 || /^\[[^\]]+\]$/.test(name) || !name.includes(':');
    if (!hostname || !hostnameOnly) {
      throw new Error(
        'AMADEUS_PUBLIC_HOSTS must contain comma-separated hostnames without ports',
      );
    }
    return hostname;
  });
  return new Set(hosts);
}

/**
 * The name the owner's phone reaches this computer by (AMADEUS_PHONE_HOST,
 * H4.4d): a private tunnel on this machine, `tailscale serve`, hands its
 * requests to the loopback port. Null when unset; a value that is not one
 * plain DNS name is ignored, so a bad file cannot keep the desktop's own
 * backend from starting.
 */
export function phoneHost(value: string | undefined): string | null {
  const name = value?.trim();
  if (!name || name.includes(':') || !name.includes('.')) return null;
  const hostname = parseHostAuthority(name);
  return hostname && !isIP(hostname) && !hostname.endsWith('.')
    ? hostname
    : null;
}

export function hostIsAllowed(
  value: unknown,
  allowed: ReadonlySet<string>,
): boolean {
  const hostname = parseHostAuthority(value);
  return hostname !== null && allowed.has(hostname);
}

export function hostValidationMiddleware(
  listenHost: string,
  publicHosts?: string,
  phone: string | null = null,
): RequestHandler {
  const declared = allowedHostnames(listenHost, publicHosts);
  const allowed = phone ? new Set([...declared, phone]) : declared;
  return (req, res, next) => {
    // Inspect Host itself, not forwarded headers or Express's proxy-aware hostname.
    const hostCount = req.rawHeaders.filter(
      (_, index) =>
        index % 2 === 0 && req.rawHeaders[index].toLowerCase() === 'host',
    ).length;
    if (hostCount !== 1 || !hostIsAllowed(req.headers.host, allowed)) {
      res.status(400).json({ statusCode: 400, message: 'Invalid Host header' });
      return;
    }
    // A phone pairs with a code (/devices/enroll) and never signs in: the
    // owner's sign-in routes are not served under its name.
    if (
      phone &&
      !declared.has(phone) &&
      parseHostAuthority(req.headers.host) === phone &&
      /^\/+auth(?:[/?;%]|$)/i.test(req.url)
    ) {
      res
        .status(403)
        .json({ statusCode: 403, message: 'Not served to the phone' });
      return;
    }
    next();
  };
}
