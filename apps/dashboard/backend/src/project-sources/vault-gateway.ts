import { gatewayAuthHeaders, gatewayUrl } from '../gateway-client';

export const VAULT_GATEWAY_CLIENT = Symbol('VAULT_GATEWAY_CLIENT');

const VAULT_RESOLVE_TIMEOUT_MS = 10_000;
const MAX_GATEWAY_RESPONSE_BYTES = 64 * 1024;

export interface VaultResolveResult {
  ref: string;
  type: 'folder' | 'note';
  name: string;
  notes?: number;
}

export interface VaultGatewayClient {
  resolve(ref: string): Promise<VaultResolveResult>;
}

export class VaultGatewayError extends Error {
  constructor(
    message: string,
    readonly statusCode: number,
  ) {
    super(message);
    this.name = 'VaultGatewayError';
  }
}

export class HttpVaultGatewayClient implements VaultGatewayClient {
  constructor(private readonly send: typeof fetch = fetch) {}

  async resolve(ref: string): Promise<VaultResolveResult> {
    const controller = new AbortController();
    const timeout = setTimeout(
      () => controller.abort(),
      VAULT_RESOLVE_TIMEOUT_MS,
    );
    try {
      const endpoint = new URL('/v1/vault/resolve', gatewayUrl());
      endpoint.searchParams.set('ref', ref);
      const response = await this.send(endpoint, {
        method: 'GET',
        headers: gatewayAuthHeaders(),
        signal: controller.signal,
      });
      const text = await readLimitedText(response);
      if (!response.ok) {
        throw new VaultGatewayError(errorMessage(text), response.status);
      }
      let decoded: unknown;
      try {
        decoded = JSON.parse(text);
      } catch {
        throw new VaultGatewayError('Gateway yanıtı geçersiz', 502);
      }
      if (!isResolveResult(decoded)) {
        throw new VaultGatewayError('Gateway yanıtı geçersiz', 502);
      }
      return decoded;
    } catch (error) {
      if (error instanceof VaultGatewayError) throw error;
      throw new VaultGatewayError('Vault\'a ulaşılamıyor', 502);
    } finally {
      clearTimeout(timeout);
    }
  }
}

async function readLimitedText(response: Response): Promise<string> {
  const reader = response.body?.getReader();
  if (!reader) return '';
  const chunks: Uint8Array[] = [];
  let size = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      size += value.byteLength;
      if (size > MAX_GATEWAY_RESPONSE_BYTES) {
        await reader.cancel();
        throw new VaultGatewayError('Gateway yanıtı çok büyük', 502);
      }
      chunks.push(value);
    }
  } finally {
    reader.releaseLock();
  }
  return new TextDecoder().decode(Buffer.concat(chunks.map((chunk) => Buffer.from(chunk))));
}

function errorMessage(text: string): string {
  try {
    const decoded = JSON.parse(text) as { error?: unknown };
    if (typeof decoded.error === 'string' && decoded.error.trim() !== '') {
      return decoded.error.slice(0, 300);
    }
  } catch {
    // Gateway error bodies are optional; callers receive a generic message.
  }
  return 'Vault yolu geçersiz veya bulunamadı';
}

function isResolveResult(value: unknown): value is VaultResolveResult {
  if (value === null || typeof value !== 'object') return false;
  const row = value as Record<string, unknown>;
  return (
    typeof row.ref === 'string' &&
    (row.type === 'folder' || row.type === 'note') &&
    typeof row.name === 'string' &&
    (row.notes === undefined ||
      (Number.isSafeInteger(row.notes) && Number(row.notes) >= 0))
  );
}
