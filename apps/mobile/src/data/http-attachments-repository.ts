import { appFetch } from './app-fetch.ts';
import type { AttachmentMetadata } from '@amadeus/chat-core';
import type { AttachmentCapabilities, AttachmentTarget, MobileConnectionConfig, PickedFile } from '../domain/entities.ts';
import type { AttachmentsRepository } from '../domain/repositories.ts';
import { HttpStatusError } from './http-client.ts';

interface CapabilitiesDto { image?: boolean; pdf?: boolean; text?: boolean; reason?: string }
interface AttachmentDto { id: string; name: string; kind: 'image' | 'pdf' | 'text'; mime: string; size: number }

// Reads a picked file's bytes. A React Native file URI is fetchable, so the default is fetch(uri).blob().
export type ReadFileBody = (uri: string) => Promise<Blob>;
const defaultReadFile: ReadFileBody = async (uri) => (await fetch(uri)).blob();

// Filename header the gateway reads: RFC 5987 encoding keeps the header ASCII, so Turkish names survive.
export function contentDisposition(name: string): string {
  const encoded = encodeURIComponent(name).replace(/['()*]/g, (char) => `%${char.charCodeAt(0).toString(16).toUpperCase()}`);
  return `attachment; filename*=UTF-8''${encoded}`;
}

// The gateway answers errors as { error } (its own) or { message } (the backend's).
async function failure(response: Response): Promise<HttpStatusError> {
  let message = `Sunucu yanıtı: ${response.status}`;
  try {
    const body = (await response.json()) as { error?: unknown; message?: unknown };
    const text = typeof body.error === 'string' ? body.error : typeof body.message === 'string' ? body.message : '';
    if (text) message = text;
  } catch { /* not JSON: keep the status line */ }
  return new HttpStatusError(response.status, message);
}

// Gateway attachment routes through the backend proxy, with the device token (see gateway-proxy.ts DEVICE_ALLOWLIST).
export function createHttpAttachmentsRepository(
  fetcher: typeof fetch = appFetch, readFile: ReadFileBody = defaultReadFile, basePath = '/gateway/v1',
): AttachmentsRepository {
  const url = (config: MobileConnectionConfig, path: string) => `${config.baseUrl.replace(/\/+$/, '')}${basePath}${path}`;
  const auth = (config: MobileConnectionConfig) => ({ Authorization: `Bearer ${config.deviceToken}` });
  return {
    async capabilities(config: MobileConnectionConfig, target: AttachmentTarget): Promise<AttachmentCapabilities> {
      const query = new URLSearchParams();
      if (target.agentId) query.set('agent_id', target.agentId);
      else {
        if (target.brand) query.set('brand', target.brand);
        if (target.model) query.set('model', target.model);
        if (target.model && target.accountId) query.set('account_id', target.accountId);
      }
      const response = await fetcher(url(config, `/chat/attachment-capabilities?${query}`), { headers: auth(config) });
      if (!response.ok) throw await failure(response);
      const dto = (await response.json()) as CapabilitiesDto;
      return { image: dto.image === true, pdf: dto.pdf === true, text: dto.text === true, reason: dto.reason ?? null };
    },
    async upload(config: MobileConnectionConfig, file: PickedFile, signal?: AbortSignal): Promise<AttachmentMetadata> {
      const body = await readFile(file.uri);
      const response = await fetcher(url(config, '/attachments'), {
        method: 'POST', signal, body,
        headers: { ...auth(config), 'Content-Type': file.mimeType || 'application/octet-stream', 'Content-Disposition': contentDisposition(file.name) },
      });
      if (!response.ok) throw await failure(response);
      const dto = (await response.json()) as AttachmentDto;
      return { id: dto.id, name: dto.name, kind: dto.kind, mime: dto.mime, size: dto.size };
    },
    async discard(config: MobileConnectionConfig, ids: string[]): Promise<void> {
      for (const id of ids) {
        const response = await fetcher(url(config, `/attachments/${encodeURIComponent(id)}`), { method: 'DELETE', headers: auth(config) });
        // 404: already gone. 409: it belongs to a sent message, which is where it should stay.
        if (!response.ok && response.status !== 404 && response.status !== 409) throw await failure(response);
      }
    },
  };
}
