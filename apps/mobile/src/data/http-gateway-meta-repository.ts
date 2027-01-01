import { appFetch } from './app-fetch.ts';
import { parseGatewayMeta, type GatewayMeta } from '@amadeus/chat-core';
import type { MobileConnectionConfig } from '../domain/entities.ts';
import { authorizedGet, HttpStatusError } from './http-client.ts';

// GET /gateway/v1/meta through the backend proxy (device allowlist). Resolves
// null when the gateway cannot say - an old gateway without the route (4xx) or
// an unreadable body - and throws only when it cannot be reached at all.
export async function fetchGatewayMeta(
  config: MobileConnectionConfig,
  fetcher: typeof fetch = appFetch,
  signal?: AbortSignal,
): Promise<GatewayMeta | null> {
  try {
    return parseGatewayMeta(await authorizedGet<unknown>(config, '/gateway/v1/meta', fetcher, signal));
  } catch (error) {
    if (error instanceof HttpStatusError && error.status >= 400 && error.status < 500) return null;
    throw error;
  }
}
