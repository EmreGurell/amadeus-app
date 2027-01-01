import type { TunnelRequest, TunnelResponse } from '../link/tunnel.ts';
import { MAC_ORIGIN } from '../domain/places.ts';
import { MacUnreachableError } from '../link/tunnel.ts';

// A chat on the computer is read with the same requests as one on the server; those to MAC_ORIGIN go into the
// encrypted tunnel.

type MacRequest = (path: string, init: TunnelRequest) => Promise<TunnelResponse>;
let macRequest: MacRequest | null = null;
export function setMacRequest(next: MacRequest | null): void { macRequest = next; }

export const isMacUrl = (url: string): boolean => url === MAC_ORIGIN || url.startsWith(`${MAC_ORIGIN}/`);

async function bodyBytes(body: unknown): Promise<Uint8Array | null> {
  if (body === undefined || body === null) return null;
  if (typeof body === 'string') return new TextEncoder().encode(body);
  if (body instanceof Uint8Array) return body;
  if (body instanceof ArrayBuffer) return new Uint8Array(body);
  // A picked file's Blob; React Native's has no arrayBuffer(), a Response made of it does.
  return new Uint8Array(await new Response(body as Blob).arrayBuffer());
}

function plainHeaders(headers: RequestInit['headers']): Record<string, string> {
  if (!headers) return {};
  if (Array.isArray(headers)) return Object.fromEntries(headers as [string, string][]);
  if (typeof (headers as Headers).forEach === 'function') {
    const out: Record<string, string> = {};
    (headers as Headers).forEach((value, name) => { out[name] = value; });
    return out;
  }
  return { ...(headers as Record<string, string>) };
}

export function routeFetch(network: typeof fetch): typeof fetch {
  return (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
    if (!isMacUrl(url)) return network(input, init);
    if (!macRequest) throw new MacUnreachableError('Bilgisayarınla eşleşme yok.');
    return await macRequest(url.slice(MAC_ORIGIN.length) || '/', {
      method: init?.method, headers: plainHeaders(init?.headers), body: await bodyBytes(init?.body), signal: init?.signal,
    }) as unknown as Response;
  }) as typeof fetch;
}

// Looked up on each call, so a test's or a polyfill's fetch is the one used.
export const appFetch: typeof fetch = routeFetch(((input: RequestInfo | URL, init?: RequestInit) => fetch(input, init)) as typeof fetch);
