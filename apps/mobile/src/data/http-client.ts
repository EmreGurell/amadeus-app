import type { MobileConnectionConfig } from '../domain/entities.ts';

export class HttpStatusError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(message);
    this.name = 'HttpStatusError';
    this.status = status;
  }
}

// The bearer device-token header every authorized request carries. Shared with
// callers that cannot go through fetch (an <Image> source fetches by itself).
export function authorizationHeader(config: Pick<MobileConnectionConfig, 'deviceToken'>): { Authorization: string } {
  return { Authorization: `Bearer ${config.deviceToken}` };
}

// The one place that knows the wire convention (bearer device token, JSON
// body) - every HTTP repository composes over this instead of calling
// fetch directly, so that convention only lives in one place.
export async function authorizedRequest<T>(
  config: MobileConnectionConfig,
  path: string,
  init: RequestInit,
  fetcher: typeof fetch,
): Promise<T> {
  const response = await fetcher(`${config.baseUrl}${path}`, {
    ...init,
    headers: { ...init.headers, ...authorizationHeader(config) },
  });
  if (!response.ok) throw new HttpStatusError(response.status, (await readErrorMessage(response)) ?? `Sunucu yanıtı: ${response.status}`);
  return (await response.json()) as T;
}

// Nest's default exception filter body is { statusCode, message, error } -
// surface that message (e.g. review()'s "Sonuç değişti veya zaten incelendi;
// yeniden yükleyin") instead of a bare status code, since it's the difference
// between "try again" and "someone else already reviewed this".
async function readErrorMessage(response: Response): Promise<string | null> {
  try {
    const body = (await response.json()) as { message?: unknown };
    return typeof body.message === 'string' ? body.message : null;
  } catch {
    return null;
  }
}

export function authorizedGet<T>(
  config: MobileConnectionConfig,
  path: string,
  fetcher: typeof fetch,
  signal?: AbortSignal,
): Promise<T> {
  return authorizedRequest<T>(config, path, { method: 'GET', signal }, fetcher);
}

export function authorizedPost<T>(
  config: MobileConnectionConfig,
  path: string,
  body: unknown,
  fetcher: typeof fetch,
): Promise<T> {
  return authorizedRequest<T>(
    config,
    path,
    { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) },
    fetcher,
  );
}

export function authorizedPatch<T>(
  config: MobileConnectionConfig,
  path: string,
  body: unknown,
  fetcher: typeof fetch,
): Promise<T> {
  return authorizedRequest<T>(
    config,
    path,
    { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) },
    fetcher,
  );
}

export function authorizedPut<T>(
  config: MobileConnectionConfig,
  path: string,
  body: unknown,
  fetcher: typeof fetch,
): Promise<T> {
  return authorizedRequest<T>(
    config,
    path,
    { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) },
    fetcher,
  );
}

export function authorizedDelete<T>(
  config: MobileConnectionConfig,
  path: string,
  fetcher: typeof fetch,
): Promise<T> {
  return authorizedRequest<T>(config, path, { method: 'DELETE' }, fetcher);
}
