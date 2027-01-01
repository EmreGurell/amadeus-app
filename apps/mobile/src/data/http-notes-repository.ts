import { appFetch } from './app-fetch.ts';
import { noteTitle } from '@amadeus/chat-core/notes';
import type { MemoryFile, MobileConnectionConfig, NoteEntry, NoteLink, NoteText, VaultSearchHit } from '../domain/entities.ts';
import type { MemoryRepository, NotesRepository } from '../domain/repositories.ts';
import { authorizedGet } from './http-client.ts';

// GET /gateway/v1/vault/browse, /v1/notes/{file,search,links} and /v1/harness/memory: the read-only entries a paired
// device has (gateway-proxy.ts DEVICE_ALLOWLIST). Rows of an unexpected shape are left out.
type Row = Record<string, unknown>;

const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const rows = (value: unknown): Row[] => (Array.isArray(value) ? value.filter((row): row is Row => typeof row === 'object' && row !== null) : []);

function get(fetcher: typeof fetch, config: MobileConnectionConfig, route: string, params: Record<string, string>, signal?: AbortSignal): Promise<Row> {
  const query = Object.entries(params).map(([key, value]) => `${key}=${encodeURIComponent(value)}`).join('&');
  return authorizedGet<Row>({ ...config, baseUrl: config.baseUrl.replace(/\/+$/, '') }, `/gateway/v1/${route}${query && `?${query}`}`, fetcher, signal);
}

export function createHttpNotesRepository(fetcher: typeof fetch = appFetch): NotesRepository {
  return {
    async browse(config, folder, signal): Promise<NoteEntry[]> {
      const body = await get(fetcher, config, 'vault/browse', folder ? { path: folder } : {}, signal);
      return rows(body.entries).filter((row) => text(row.path) !== '').map((row) => {
        const path = text(row.path);
        const isFolder = row.type === 'folder';
        return { path, name: isFolder ? text(row.name) || path : noteTitle(path), folder: isFolder, ...(isFolder && typeof row.notes === 'number' && row.notes_capped !== true && { notes: row.notes }) };
      });
    },
    async search(config, query, signal): Promise<VaultSearchHit[]> {
      const body = await get(fetcher, config, 'notes/search', { q: query }, signal);
      return rows(body.hits).filter((row) => text(row.path) !== '').map((row) => ({ path: text(row.path), title: noteTitle(text(row.path)), snippet: text(row.snippet) }));
    },
    async read(config, path, signal): Promise<NoteText> {
      const body = await get(fetcher, config, 'notes/file', { path }, signal);
      if (typeof body.content !== 'string') throw new Error('Not okunamadı');
      return { path: text(body.path) || path, content: body.content };
    },
    async links(config, path, signal): Promise<NoteLink[]> {
      const body = await get(fetcher, config, 'notes/links', { path }, signal);
      return rows(body.links).map((row) => ({ target: text(row.target), path: text(row.path) })).filter((link) => link.target !== '' && link.path !== '');
    },
  };
}

const LAYERS = new Set(['shared', 'project', 'agent']);

export function createHttpMemoryRepository(fetcher: typeof fetch = appFetch): MemoryRepository {
  return {
    async list(config, signal): Promise<MemoryFile[]> {
      const body = await get(fetcher, config, 'harness/memory', {}, signal);
      return rows(body.files).filter((row) => LAYERS.has(text(row.layer)) && text(row.text) !== '').map((row) => ({
        layer: row.layer as MemoryFile['layer'], id: text(row.id), name: text(row.name), file: row.file === 'USER' || row.file === 'ARCHIVE' ? row.file : 'MEMORY', text: text(row.text),
      }));
    },
  };
}
