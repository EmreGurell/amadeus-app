import { appFetch } from './app-fetch.ts';
import type { AccountSummary, MobileConnectionConfig } from '../domain/entities.ts';
import type { AccountsRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';
import { accountRows, brandAccountOf } from './http-model-catalog-repository.ts';

// A credential kind has the backend's shape (subscription-cli, oauth-token, api-key); anything else is unknown.
const AUTH_KIND = /^[a-z][a-z-]{0,31}$/;
// Suffixes that name a private network or a reserved, never public, zone (same list as the backend's isPublicHostname).
const NON_PUBLIC_SUFFIXES = new Set([
  'local', 'localhost', 'localdomain', 'internal', 'intranet', 'lan', 'home', 'corp', 'private', 'arpa', 'invalid', 'test',
  'example',
]);
const LABEL = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/;

// A public domain name: at least two LDH labels and an alphabetic top label, so no IP address (v4 or v6), no
// localhost, no single-label name and nothing under an internal suffix. Nothing with a scheme, user, port, path or query
// passes. A defence against an older or faulty backend: the current one sends only the catalog's public host.
export function isPublicHostname(host: string): boolean {
  if (host.length === 0 || host.length > 253) return false;
  const labels = host.toLowerCase().split('.');
  if (labels.length < 2 || !labels.every((label) => LABEL.test(label))) return false;
  const top = labels[labels.length - 1]!;
  return /^[a-z]{2,63}$/.test(top) && !NON_PUBLIC_SUFFIXES.has(top);
}

// `GET /accounts` (backend), for the read-only account screen. Same list checks as the model picker (accountRows); a
// row then keeps only the fields the screen shows. An older backend still sends secret_ref, config_path and base_url
// to a phone: they are never copied, and no host is guessed from base_url. An account marked custom keeps no host,
// whatever the row says.
export function parseAccountSummaries(raw: unknown): AccountSummary[] {
  return accountRows(raw).map((row) => {
    const endpointCustom = row.endpoint_custom === true;
    const host = typeof row.endpoint_host === 'string' ? row.endpoint_host.toLowerCase() : null;
    return {
      ...brandAccountOf(row),
      auth: typeof row.auth === 'string' && AUTH_KIND.test(row.auth) ? row.auth : null,
      local: row.local === true,
      endpointHost: !endpointCustom && host !== null && isPublicHostname(host) ? host : null,
      endpointCustom,
    };
  });
}

export function createHttpAccountsRepository(fetcher: typeof fetch = appFetch): AccountsRepository {
  return {
    async list(config: MobileConnectionConfig): Promise<AccountSummary[]> {
      return parseAccountSummaries(await authorizedGet<unknown>(config, '/accounts', fetcher));
    },
  };
}
